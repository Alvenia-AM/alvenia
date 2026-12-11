// SPDX-License-Identifier: EUPL-1.2

package rubygems

import (
	"bytes"
	"encoding/binary"
	"maps"
	"math"
	"slices"
	"strings"
)

// marshal writes Ruby's Marshal format 4.8, the subset a gem's specification needs: nil, booleans, positive
// integers, UTF-8 strings, symbols, arrays, hashes of strings, plain objects, and objects dumped by marshal_dump (type U)
// or _dump (type u). Symbols are written whole each time, which Marshal.load accepts as it reads each one.
type marshal struct {
	b bytes.Buffer
}

// long writes a count or a length as Marshal does an integer: up to 122 in one byte, shifted by 5, larger ones
// as their little-endian bytes after their count. A specification writes no negative one.
func (m *marshal) long(
	n int,
) {
	if n < 0 || n > math.MaxInt32 {
		panic("Marshal writes an integer from 0 to 2^31-1 here")
	}
	v := uint32(n)
	switch {
	case v == 0:
		m.b.WriteByte(0)
		return
	case v < 123:
		m.b.WriteByte(byte(v) + 5)
		return
	}
	var raw [4]byte
	binary.LittleEndian.PutUint32(raw[:], v)
	// The count of bytes is written as a byte itself.
	var count byte = 4
	for raw[count-1] == 0 {
		count--
	}
	m.b.WriteByte(count)
	m.b.Write(raw[:count])
}

func (m *marshal) bytes(
	s string,
) {
	m.long(len(s))
	m.b.WriteString(s)
}

func (m *marshal) symbol(
	s string,
) {
	m.b.WriteByte(':')
	m.bytes(s)
}

func (m *marshal) null() {
	m.b.WriteByte('0')
}

func (m *marshal) boolean(
	v bool,
) {
	if v {
		m.b.WriteByte('T')
		return
	}
	m.b.WriteByte('F')
}

func (m *marshal) integer(
	n int,
) {
	m.b.WriteByte('i')
	m.long(n)
}

// str writes a UTF-8 string: its bytes, then the instance variable E = true that marks the encoding.
func (m *marshal) str(
	s string,
) {
	m.b.WriteString(`I"`)
	m.bytes(s)
	m.long(1)
	m.symbol("E")
	m.boolean(true)
}

func (m *marshal) array(
	n int,
) {
	m.b.WriteByte('[')
	m.long(n)
}

func (m *marshal) strings(
	values []string,
) {
	m.array(len(values))
	for _, v := range values {
		m.str(v)
	}
}

// stringHash writes a hash of strings, its keys sorted so the same hash always writes the same bytes.
func (m *marshal) stringHash(
	h map[string]string,
) {
	m.b.WriteByte('{')
	m.long(len(h))
	for _, k := range slices.Sorted(maps.Keys(h)) {
		m.str(k)
		m.str(h[k])
	}
}

// userMarshal starts an object its class dumps with marshal_dump: the class, then the dumped value.
func (m *marshal) userMarshal(
	class string,
) {
	m.b.WriteByte('U')
	m.symbol(class)
}

// object starts a plain object of n instance variables, each written as a symbol then its value.
func (m *marshal) object(
	class string,
	n int,
) {
	m.b.WriteByte('o')
	m.symbol(class)
	m.long(n)
}

// version writes a Gem::Version, which dumps as [version].
func (m *marshal) version(
	v string,
) {
	m.userMarshal("Gem::Version")
	m.array(1)
	m.str(v)
}

// requirement writes a Gem::Requirement, which dumps as [[[operator, Gem::Version], ...]].
func (m *marshal) requirement(
	r requirement,
) {
	m.userMarshal("Gem::Requirement")
	m.array(1)
	m.array(len(r))
	for _, c := range r {
		m.array(2)
		m.str(c.op)
		m.version(c.version)
	}
}

// quickSpec is the specification gem install reads from quick/Marshal.4.8/<gem>.gemspec.rz before it zlib
// compresses it: a Gem::Specification, which dumps with _dump as the Marshal of an array of its fields.
func quickSpec(
	s spec,
) []byte {
	var fields marshal
	fields.b.WriteString("\x04\x08")
	fields.array(19)
	fields.str(s.RubygemsVersion)
	fields.integer(s.SpecificationVersion)
	fields.str(s.Name)
	fields.version(string(s.Version))
	// The date is left out: Gem::Specification takes today's for none.
	fields.null()
	fields.str(s.Summary)
	fields.requirement(s.Ruby)
	fields.requirement(s.Rubygems)
	fields.str(s.Platform)
	fields.array(len(s.Dependencies))
	for _, d := range s.Dependencies {
		fields.object("Gem::Dependency", 5)
		fields.symbol("@name")
		fields.str(d.Name)
		fields.symbol("@requirement")
		fields.requirement(d.Requirement)
		fields.symbol("@type")
		// The YAML writes the symbol as :runtime.
		fields.symbol(strings.TrimPrefix(d.Type, ":"))
		fields.symbol("@prerelease")
		fields.boolean(false)
		fields.symbol("@version_requirements")
		fields.requirement(d.Requirement)
	}
	// rubyforge_project, gone from RubyGems and kept empty.
	fields.str("")
	fields.strings(s.Email)
	fields.strings(s.Authors)
	fields.str(s.Description)
	fields.str(s.Homepage)
	// has_rdoc, always true since RubyGems 1.3.
	fields.boolean(true)
	// The platform once more: Gem::Specification takes it as text.
	fields.str(s.Platform)
	fields.strings(s.Licenses)
	fields.stringHash(s.Metadata)

	var outer marshal
	outer.b.WriteString("\x04\x08")
	outer.b.WriteByte('u')
	outer.symbol("Gem::Specification")
	outer.long(fields.b.Len())
	outer.b.Write(fields.b.Bytes())
	return outer.b.Bytes()
}
