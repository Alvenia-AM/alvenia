// SPDX-License-Identifier: EUPL-1.2

package apt

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	"github.com/alvenia-am/alvenia/internal/format/archive"
)

var (
	// validPackage is a Debian package name, as policy 5.6.1 defines it.
	validPackage = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)
	// validVersion is [epoch:]upstream[-revision], as policy 5.6.12 allows its characters.
	validVersion = regexp.MustCompile(`^([0-9]+:)?[0-9A-Za-z][0-9A-Za-z.+~-]*$`)
	// validArchitecture is a Debian architecture such as amd64, arm64 or all.
	validArchitecture = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	// computed are the fields an index writes of the file itself, never taken from a package.
	computed = map[string]bool{"filename": true, "size": true, "md5sum": true, "sha1": true, "sha256": true, "sha512": true}
)

// maxMember bounds the control.tar of a package, a few KiB in practice.
const maxMember = 16 << 20

// field is one field of a control paragraph, its value with its continuation lines.
type field struct {
	name  string
	value string
}

// control is what an index needs of a package's control file: its fields in their order.
type control struct {
	fields []field
}

// get is the value of the field name, case aside as deb822 has it.
func (c control) get(
	name string,
) string {
	for _, f := range c.fields {
		if strings.EqualFold(f.name, name) {
			return f.value
		}
	}
	return ""
}

// paragraph writes the fields as a Packages entry starts, without those an index computes.
func (c control) paragraph() string {
	var b strings.Builder
	for _, f := range c.fields {
		if computed[strings.ToLower(f.name)] {
			continue
		}
		b.WriteString(f.name + ": " + f.value + "\n")
	}
	return b.String()
}

// source is the source package's name: Source without its version, or the package's own name.
func (c control) source() string {
	if s, _, _ := strings.Cut(c.get("Source"), " "); s != "" {
		return s
	}
	return c.get("Package")
}

// check refuses what would break an index or a path.
func (c control) check() error {
	switch {
	case !validPackage.MatchString(c.get("Package")):
		return fmt.Errorf("invalid package name %q", c.get("Package"))
	case !validVersion.MatchString(c.get("Version")):
		return fmt.Errorf("invalid version %q", c.get("Version"))
	case !validArchitecture.MatchString(c.get("Architecture")):
		return fmt.Errorf("invalid architecture %q", c.get("Architecture"))
	case !validPackage.MatchString(c.source()):
		return fmt.Errorf("invalid source package %q", c.source())
	}
	return nil
}

// parseControl reads a control file: one paragraph of Name: value fields, a value going on over the lines that
// start with a space or a tab.
func parseControl(
	raw []byte,
) (control, error) {
	var c control
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.TrimSpace(line) == "":
			// One paragraph: a blank line ends it.
			if len(c.fields) > 0 {
				return c.checked()
			}
		case line[0] == ' ' || line[0] == '\t':
			if len(c.fields) == 0 {
				return control{}, errors.New("the control file starts with a continuation line")
			}
			c.fields[len(c.fields)-1].value += "\n" + line
		default:
			name, value, ok := strings.Cut(line, ":")
			if !ok || name == "" || strings.ContainsAny(name, " \t") {
				return control{}, fmt.Errorf("invalid control line %q", line)
			}
			// A field twice would let the index say what the check never saw.
			if slices.ContainsFunc(c.fields, func(f field) bool {
				return strings.EqualFold(f.name, name)
			}) {
				return control{}, fmt.Errorf("the field %s appears twice", name)
			}
			c.fields = append(c.fields, field{name: name, value: strings.TrimSpace(value)})
		}
	}
	return c.checked()
}

// checked is c once its check passes, or none.
func (c control) checked() (control, error) {
	if err := c.check(); err != nil {
		return control{}, err
	}
	return c, nil
}

// readControl reads the control file of a .deb: an ar archive whose control.tar, compressed with gzip, xz or
// zstd or not at all, holds ./control.
func readControl(
	deb io.Reader,
) (control, error) {
	r := bufio.NewReader(deb)
	magic := make([]byte, 8)
	if _, err := io.ReadFull(r, magic); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return control{}, fmt.Errorf("read the .deb: %w", err)
	}
	if string(magic) != "!<arch>\n" {
		return control{}, errors.New("not a .deb: no ar archive")
	}
	for {
		header := make([]byte, 60)
		if _, err := io.ReadFull(r, header); err != nil {
			return control{}, endOfArchive(err)
		}
		// GNU ar ends a name with a slash.
		name := strings.TrimSuffix(strings.TrimSpace(string(header[:16])), "/")
		size, err := strconv.ParseInt(strings.TrimSpace(string(header[48:58])), 10, 64)
		if err != nil || size < 0 || string(header[58:60]) != "`\n" {
			return control{}, errors.New("not a .deb: a broken ar header")
		}
		if strings.HasPrefix(name, "control.tar") {
			if size > maxMember {
				return control{}, fmt.Errorf("the control.tar is larger than %d MiB", maxMember>>20)
			}
			// Read before trusting the size the header claims.
			member, err := io.ReadAll(io.LimitReader(r, size))
			if err != nil {
				return control{}, fmt.Errorf("read the control.tar: %w", err)
			}
			if int64(len(member)) != size {
				return control{}, errors.New("not a .deb: the control.tar is cut short")
			}
			return controlOf(name, member)
		}
		// Members are padded to an even size.
		if _, err := r.Discard(int(size + size%2)); err != nil {
			return control{}, endOfArchive(err)
		}
	}
}

// endOfArchive is what reading past a member says: the archive ending holds no control.tar, any other failure
// is the read's.
func endOfArchive(
	err error,
) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("not a .deb: no control.tar member")
	}
	return fmt.Errorf("read the .deb: %w", err)
}

// controlOf reads ./control in the control.tar member named name.
func controlOf(
	name string,
	member []byte,
) (control, error) {
	var tarball io.Reader
	var err error
	switch strings.TrimPrefix(name, "control.tar") {
	case "":
		tarball = bytes.NewReader(member)
	case ".gz":
		tarball, err = gzip.NewReader(bytes.NewReader(member))
	case ".xz":
		// The dictionary a stream may claim is bounded as zstd's window is.
		tarball, err = xz.ReaderConfig{DictCap: 8 << 20}.NewReader(bytes.NewReader(member))
	case ".zst":
		var z *zstd.Decoder
		// A control.tar is a few KiB: the window a stream may claim is bounded, and one goroutine decodes it.
		if z, err = zstd.NewReader(bytes.NewReader(member), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(8<<20)); err == nil {
			defer z.Close()
			tarball = z
		}
	default:
		return control{}, fmt.Errorf("%s: an unknown compression", name)
	}
	if err != nil {
		return control{}, fmt.Errorf("decompress the %s: %w", name, err)
	}
	raw, err := archive.TarFile(tarball, "./control")
	if err != nil {
		return control{}, err
	}
	return parseControl(raw)
}
