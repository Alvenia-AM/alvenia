// SPDX-License-Identifier: EUPL-1.2

package rubygems

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/alvenia-am/alvenia/internal/format/archive"
)

var (
	// validName is what RubyGems accepts as a gem's name.
	validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// validVersion is a canonical Gem::Version: numbers and letters in segments, a prerelease when one holds a
	// letter. gem build writes 1.0-a as 1.0.pre.a, so a dash only ever parts a version from its platform.
	validVersion = regexp.MustCompile(`^[0-9]+(?:\.[0-9A-Za-z]+)*$`)
	// validPlatform is ruby or a platform such as x86_64-linux.
	validPlatform = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	validOperator = map[string]bool{"=": true, "!=": true, ">": true, "<": true, ">=": true, "<=": true, "~>": true}
)

// constraint is one operator and version of a requirement, such as >= 1.3.
type constraint struct {
	op      string
	version string
}

func newConstraint(
	op string,
	version string,
) (constraint, error) {
	if !validOperator[op] || !validVersion.MatchString(version) {
		return constraint{}, fmt.Errorf("invalid requirement %q", op+" "+version)
	}
	return constraint{op: op, version: version}, nil
}

// requirement is a Gem::Requirement: constraints that all hold.
type requirement []constraint

// String writes the requirement as the compact index does: constraints joined by &.
func (r requirement) String() string {
	parts := make([]string, len(r))
	for i, c := range r {
		parts[i] = c.op + " " + c.version
	}
	return strings.Join(parts, "&")
}

// any reports whether the requirement is >= 0, which allows every version.
func (r requirement) any() bool {
	return len(r) == 0 || (len(r) == 1 && r[0].op == ">=" && r[0].version == "0")
}

// UnmarshalYAML reads a Gem::Requirement as a gem's YAML writes it: requirements, a list of [operator, version].
func (r *requirement) UnmarshalYAML(
	node *yaml.Node,
) error {
	var raw struct {
		Requirements []yaml.Node `yaml:"requirements"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	*r = nil
	for _, pair := range raw.Requirements {
		if pair.Kind != yaml.SequenceNode || len(pair.Content) != 2 {
			return errors.New("a requirement is not an [operator, version] pair")
		}
		var v struct {
			Version string `yaml:"version"`
		}
		if err := pair.Content[1].Decode(&v); err != nil {
			return err
		}
		c, err := newConstraint(pair.Content[0].Value, v.Version)
		if err != nil {
			return err
		}
		*r = append(*r, c)
	}
	return nil
}

// MarshalJSON and UnmarshalJSON keep a requirement in the attributes as its compact index text.
func (r requirement) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.String())
}

func (r *requirement) UnmarshalJSON(
	raw []byte,
) error {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	*r = nil
	for _, part := range strings.Split(text, "&") {
		if part == "" {
			continue
		}
		op, version, _ := strings.Cut(part, " ")
		c, err := newConstraint(op, version)
		if err != nil {
			return err
		}
		*r = append(*r, c)
	}
	return nil
}

// dependency is a Gem::Dependency.
type dependency struct {
	Name        string      `yaml:"name" json:"name"`
	Requirement requirement `yaml:"requirement" json:"requirement"`
	Type        string      `yaml:"type" json:"type"`
}

// gemVersion is a gem's version, a Gem::Version mapping in its YAML.
type gemVersion string

func (v *gemVersion) UnmarshalYAML(
	node *yaml.Node,
) error {
	var raw struct {
		Version string `yaml:"version"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	*v = gemVersion(raw.Version)
	return nil
}

// emails is a gem's email, one address or a list of them in its YAML.
type emails []string

func (e *emails) UnmarshalYAML(
	node *yaml.Node,
) error {
	if node.Kind == yaml.ScalarNode {
		// email: with no value is no address.
		if node.Tag == "!!null" {
			*e = nil
		} else {
			*e = emails{node.Value}
		}
		return nil
	}
	return node.Decode((*[]string)(e))
}

// spec is what Alvenia keeps of a gem's specification, read from its YAML: what the compact index and gem
// install read.
type spec struct {
	Name    string     `json:"name" yaml:"name"`
	Version gemVersion `json:"version" yaml:"version"`
	// Platform is ruby for a gem of no platform.
	Platform             string            `json:"platform" yaml:"platform"`
	Checksum             string            `json:"checksum" yaml:"-"`
	Dependencies         []dependency      `json:"dependencies" yaml:"dependencies"`
	Ruby                 requirement       `json:"ruby" yaml:"required_ruby_version"`
	Rubygems             requirement       `json:"rubygems" yaml:"required_rubygems_version"`
	RubygemsVersion      string            `json:"rubygems_version" yaml:"rubygems_version"`
	SpecificationVersion int               `json:"specification_version" yaml:"specification_version"`
	Summary              string            `json:"summary" yaml:"summary"`
	Description          string            `json:"description" yaml:"description"`
	Homepage             string            `json:"homepage" yaml:"homepage"`
	Authors              []string          `json:"authors" yaml:"authors"`
	Email                emails            `json:"email" yaml:"email"`
	Licenses             []string          `json:"licenses" yaml:"licenses"`
	Metadata             map[string]string `json:"metadata" yaml:"metadata"`
}

// key is a version as the compact index names it: version, then -platform for a platform gem.
func (s spec) key() string {
	if s.Platform == "ruby" {
		return string(s.Version)
	}
	return string(s.Version) + "-" + s.Platform
}

// full is the gem's file name without .gem.
func (s spec) full() string {
	return s.Name + "-" + s.key()
}

// readSpec reads the specification a .gem carries in metadata.gz, a tar member holding its YAML.
func readSpec(
	gem io.Reader,
) (spec, error) {
	zipped, err := archive.TarFile(gem, "metadata.gz")
	if err != nil {
		return spec{}, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(zipped))
	if err != nil {
		return spec{}, fmt.Errorf("metadata.gz is not gzipped: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(gz, archive.MaxFile+1))
	if err != nil {
		return spec{}, fmt.Errorf("read metadata.gz: %w", err)
	}
	if len(raw) > archive.MaxFile {
		return spec{}, fmt.Errorf("the specification is larger than %d MiB", archive.MaxFile>>20)
	}
	var s spec
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return spec{}, fmt.Errorf("the specification is not valid: %w", err)
	}
	if s.Platform == "" {
		s.Platform = "ruby"
	}
	if err := s.check(); err != nil {
		return spec{}, err
	}
	return s, nil
}

// check refuses what would break the index or a name in a path.
func (s spec) check() error {
	switch {
	case !validName.MatchString(s.Name):
		return fmt.Errorf("invalid gem name %q", s.Name)
	case !validVersion.MatchString(string(s.Version)):
		return fmt.Errorf("invalid version %q", s.Version)
	case !validPlatform.MatchString(s.Platform):
		return fmt.Errorf("invalid platform %q", s.Platform)
	}
	for _, d := range s.Dependencies {
		if !validName.MatchString(d.Name) || (d.Type != ":runtime" && d.Type != ":development") {
			return fmt.Errorf("invalid dependency %q of type %q", d.Name, d.Type)
		}
	}
	return nil
}
