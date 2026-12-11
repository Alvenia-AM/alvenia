// SPDX-License-Identifier: EUPL-1.2

package yum

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
)

// The tags of an RPM header a repository's metadata reads, as rpmtag.h numbers them.
const (
	tagName        = 1000
	tagVersion     = 1001
	tagRelease     = 1002
	tagEpoch       = 1003
	tagSummary     = 1004
	tagDescription = 1005
	tagBuildTime   = 1006
	tagBuildHost   = 1007
	tagSize        = 1009
	tagLongSize    = 5009
	// The payload's size is in the signature header, as rpm reads ARCHIVESIZE: 32 bits, or 64 from 4 GiB.
	sigTagPayloadSize     = 1007
	sigTagLongArchiveSize = 271
	tagVendor             = 1011
	tagLicense            = 1014
	tagPackager           = 1015
	tagGroup              = 1016
	tagURL                = 1020
	tagArch               = 1022
	tagFileModes          = 1030
	tagSourceRPM          = 1044
	tagProvideName        = 1047
	tagRequireFlags       = 1048
	tagRequireName        = 1049
	tagRequireVersion     = 1050
	tagConflictFlags      = 1053
	tagConflictName       = 1054
	tagConflictVer        = 1055
	tagObsoleteName       = 1090
	tagProvideFlags       = 1112
	tagProvideVersion     = 1113
	tagObsoleteFlags      = 1114
	tagObsoleteVer        = 1115
	tagDirIndexes         = 1116
	tagBaseNames          = 1117
	tagDirNames           = 1118
)

// The types of a header entry's data.
const (
	typeInt16       = 3
	typeInt32       = 4
	typeInt64       = 5
	typeString      = 6
	typeStringArray = 8
	typeI18NString  = 9
)

var (
	// validName is an RPM name, version, release or architecture: no space, slash or path element.
	validName = regexp.MustCompile(`^[A-Za-z0-9_+.~^-]{1,255}$`)
	// errNotRPM refuses what is no RPM package.
	errNotRPM = errors.New("not an RPM package")
)

// maxHeader bounds a header's entries and data: a package's file list stays well under it.
const maxHeader = 64 << 20

// maxItems bounds the values of an entry read, whatever count a header claims: a package's file list holds
// thousands, and empty strings or 16-bit integers would otherwise grow tenfold in memory.
const maxItems = 1 << 20

// dependency is one provides, requires, conflicts or obsoletes entry.
type dependency struct {
	Name    string `json:"name"`
	Flags   string `json:"flags,omitempty"`
	Epoch   string `json:"epoch,omitempty"`
	Version string `json:"ver,omitempty"`
	Release string `json:"rel,omitempty"`
	// Pre marks a requirement needed before the package installs.
	Pre bool `json:"pre,omitempty"`
}

// file is a path the package installs, with whether it is a directory.
type file struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir,omitempty"`
}

// rpmPackage is what the metadata of a repository says of a package, read from its header.
type rpmPackage struct {
	Name        string       `json:"name"`
	Epoch       string       `json:"epoch"`
	Version     string       `json:"version"`
	Release     string       `json:"release"`
	Arch        string       `json:"arch"`
	Summary     string       `json:"summary"`
	Description string       `json:"description"`
	Packager    string       `json:"packager"`
	URL         string       `json:"url"`
	BuildTime   int64        `json:"build_time"`
	Installed   int64        `json:"installed_size"`
	Archive     int64        `json:"archive_size"`
	License     string       `json:"license"`
	Vendor      string       `json:"vendor"`
	Group       string       `json:"group"`
	BuildHost   string       `json:"build_host"`
	SourceRPM   string       `json:"source_rpm"`
	HeaderStart int64        `json:"header_start"`
	HeaderEnd   int64        `json:"header_end"`
	Provides    []dependency `json:"provides"`
	Requires    []dependency `json:"requires"`
	Conflicts   []dependency `json:"conflicts"`
	Obsoletes   []dependency `json:"obsoletes"`
	Files       []file       `json:"files"`
}

// fileName is the name rpmbuild gives the package: name-version-release.arch.rpm.
func (p rpmPackage) fileName() string {
	return p.Name + "-" + p.Version + "-" + p.Release + "." + p.Arch + ".rpm"
}

// header is the entries of an RPM header, by tag.
type header struct {
	entries map[uint32]entry
	data    []byte
}

// entry is where a tag's data lies, as unsigned as the header writes it.
type entry struct {
	kind   uint32
	offset uint32
	count  uint32
}

// within reports whether count items of width bytes from offset lie in the data.
func (h header) within(
	e entry,
	width uint64,
) bool {
	return uint64(e.offset)+uint64(e.count)*width <= uint64(len(h.data))
}

// readHeader reads a header structure at r: its magic, then its entries and their data; it counts the bytes read.
func readHeader(
	r io.Reader,
) (header, int64, error) {
	intro := make([]byte, 16)
	if err := readFull(r, intro); err != nil {
		return header{}, 0, err
	}
	if !bytes.Equal(intro[:3], []byte{0x8e, 0xad, 0xe8}) {
		return header{}, 0, errNotRPM
	}
	count := int64(binary.BigEndian.Uint32(intro[8:12]))
	size := int64(binary.BigEndian.Uint32(intro[12:16]))
	if count*16+size > maxHeader {
		return header{}, 0, fmt.Errorf("an RPM header larger than %d MiB", maxHeader>>20)
	}
	raw := make([]byte, count*16+size)
	if err := readFull(r, raw); err != nil {
		return header{}, 0, err
	}
	h := header{entries: map[uint32]entry{}, data: raw[count*16:]}
	for i := range count {
		e := raw[i*16 : i*16+16]
		h.entries[binary.BigEndian.Uint32(e)] = entry{
			kind:   binary.BigEndian.Uint32(e[4:]),
			offset: binary.BigEndian.Uint32(e[8:]),
			count:  binary.BigEndian.Uint32(e[12:]),
		}
	}
	return h, 16 + count*16 + size, nil
}

// strings is the strings of tag: one for a string, all of an array.
func (h header) strings(
	tag uint32,
) []string {
	return h.stringsUpTo(tag, maxItems)
}

// stringsUpTo reads at most limit strings of tag, so a caller wanting one decodes no more.
func (h header) stringsUpTo(
	tag uint32,
	limit uint32,
) []string {
	e, ok := h.entries[tag]
	text := e.kind == typeString || e.kind == typeStringArray || e.kind == typeI18NString
	// A string's length is known once read: only its start must lie in the data.
	if !ok || !text || uint64(e.offset) > uint64(len(h.data)) {
		return nil
	}
	n := min(e.count, limit)
	if e.kind == typeString {
		n = 1
	}
	out := make([]string, 0, min(n, 1<<16))
	rest := h.data[e.offset:]
	for range n {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return out
		}
		out = append(out, string(rest[:end]))
		rest = rest[end+1:]
	}
	return out
}

// text is the first string of tag, an I18N string's default.
func (h header) text(
	tag uint32,
) string {
	if s := h.stringsUpTo(tag, 1); len(s) > 0 {
		return s[0]
	}
	return ""
}

// readFull fills buf from r: a file too short is no RPM, any other failure is the read's.
func readFull(
	r io.Reader,
	buf []byte,
) error {
	_, err := io.ReadFull(r, buf)
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errNotRPM
	case err != nil:
		return fmt.Errorf("read the .rpm: %w", err)
	}
	return nil
}

// ints is the integers of tag, of 16, 32 or 64 bits.
func (h header) ints(
	tag uint32,
) []int64 {
	return h.intsUpTo(tag, maxItems)
}

// intsUpTo reads at most limit integers of tag.
func (h header) intsUpTo(
	tag uint32,
	limit uint32,
) []int64 {
	e, ok := h.entries[tag]
	width := map[uint32]uint64{typeInt16: 2, typeInt32: 4, typeInt64: 8}[e.kind]
	if !ok || width == 0 || !h.within(e, width) {
		return nil
	}
	out := make([]int64, min(e.count, limit))
	for i := range out {
		at := h.data[uint64(e.offset)+uint64(i)*width:]
		switch width {
		case 2:
			out[i] = int64(binary.BigEndian.Uint16(at))
		case 4:
			out[i] = int64(binary.BigEndian.Uint32(at))
		default:
			out[i] = int64(min(binary.BigEndian.Uint64(at), math.MaxInt64))
		}
	}
	return out
}

// number is the first integer of tag, -1 without one.
func (h header) number(
	tag uint32,
) int64 {
	if v := h.intsUpTo(tag, 1); len(v) > 0 {
		return v[0]
	}
	return -1
}

// readRPM reads an RPM package's header: the 96-byte lead, the signature header padded to 8 bytes, then the
// header the metadata describes, whose byte range it records.
func readRPM(
	r io.Reader,
) (rpmPackage, error) {
	br := bufio.NewReader(r)
	lead := make([]byte, 96)
	if err := readFull(br, lead); err != nil {
		return rpmPackage{}, err
	}
	if !bytes.Equal(lead[:4], []byte{0xed, 0xab, 0xee, 0xdb}) {
		return rpmPackage{}, errNotRPM
	}
	sig, signature, err := readHeader(br)
	if err != nil {
		return rpmPackage{}, err
	}
	pad := (8 - signature%8) % 8
	if err := readFull(br, make([]byte, pad)); err != nil {
		return rpmPackage{}, err
	}
	start := 96 + signature + pad
	h, size, err := readHeader(br)
	if err != nil {
		return rpmPackage{}, err
	}
	p := rpmPackage{
		Name:        h.text(tagName),
		Version:     h.text(tagVersion),
		Release:     h.text(tagRelease),
		Arch:        h.text(tagArch),
		Summary:     h.text(tagSummary),
		Description: h.text(tagDescription),
		Packager:    h.text(tagPackager),
		URL:         h.text(tagURL),
		BuildTime:   max(h.number(tagBuildTime), 0),
		Installed:   max(h.number(tagSize), 0),
		License:     h.text(tagLicense),
		Vendor:      h.text(tagVendor),
		Group:       h.text(tagGroup),
		BuildHost:   h.text(tagBuildHost),
		SourceRPM:   h.text(tagSourceRPM),
		HeaderStart: start,
		HeaderEnd:   start + size,
		Epoch:       "0",
	}
	// A package of 4 GiB or more gives its sizes in their LONG tags.
	if long := h.number(tagLongSize); long > 0 {
		p.Installed = long
	}
	p.Archive = max(sig.number(sigTagPayloadSize), sig.number(sigTagLongArchiveSize), 0)
	if epoch := h.number(tagEpoch); epoch >= 0 {
		p.Epoch = fmt.Sprint(epoch)
	}
	// A source package names no source package of its own: it is not served.
	if p.SourceRPM == "" {
		return rpmPackage{}, errors.New("a source RPM: only binary packages are served")
	}
	for _, s := range []string{p.Name, p.Version, p.Release, p.Arch} {
		if !validName.MatchString(s) {
			return rpmPackage{}, fmt.Errorf("invalid name, version, release or architecture %q", s)
		}
	}
	p.Provides = dependencies(h, tagProvideName, tagProvideFlags, tagProvideVersion)
	p.Requires = dependencies(h, tagRequireName, tagRequireFlags, tagRequireVersion)
	p.Conflicts = dependencies(h, tagConflictName, tagConflictFlags, tagConflictVer)
	p.Obsoletes = dependencies(h, tagObsoleteName, tagObsoleteFlags, tagObsoleteVer)
	p.Files = files(h)
	return p, nil
}

// The sense bits of a dependency's flags.
const (
	senseLess    = 1 << 1
	senseGreater = 1 << 2
	senseEqual   = 1 << 3
	// sensePre is what createrepo calls pre: a prerequisite, or a requirement of the pre or post scriptlet.
	sensePre = 1<<6 | 1<<9 | 1<<10
)

// dependencies reads the entries of a dependency kind: their names, flags and versions, side by side.
func dependencies(
	h header,
	nameTag uint32,
	flagsTag uint32,
	versionTag uint32,
) []dependency {
	names, flags, versions := h.strings(nameTag), h.ints(flagsTag), h.strings(versionTag)
	out := []dependency{}
	for i, name := range names {
		// rpmlib() requirements are rpm's own features, which no package provides.
		if strings.HasPrefix(name, "rpmlib(") {
			continue
		}
		d := dependency{Name: name}
		var f int64
		if i < len(flags) {
			f = flags[i]
		}
		d.Pre = f&sensePre != 0
		switch f & (senseLess | senseGreater | senseEqual) {
		case senseLess:
			d.Flags = "LT"
		case senseGreater:
			d.Flags = "GT"
		case senseEqual:
			d.Flags = "EQ"
		case senseLess | senseEqual:
			d.Flags = "LE"
		case senseGreater | senseEqual:
			d.Flags = "GE"
		}
		if i < len(versions) && versions[i] != "" && d.Flags != "" {
			d.Epoch, d.Version, d.Release = splitEVR(versions[i])
		}
		out = append(out, d)
	}
	return out
}

// splitEVR splits [epoch:]version[-release], the epoch 0 when not given.
func splitEVR(
	evr string,
) (string, string, string) {
	epoch := "0"
	if e, rest, ok := strings.Cut(evr, ":"); ok {
		epoch, evr = e, rest
	}
	version, release, _ := strings.Cut(evr, "-")
	return epoch, version, release
}

// files reads the paths a package installs, from its directory names, indexes and base names.
func files(
	h header,
) []file {
	dirs := h.strings(tagDirNames)
	indexes := h.ints(tagDirIndexes)
	names := h.strings(tagBaseNames)
	modes := h.ints(tagFileModes)
	out := []file{}
	for i, name := range names {
		// ints reads unsigned values: an index is never negative, only past the directories of a broken header.
		if i >= len(indexes) || indexes[i] >= int64(len(dirs)) {
			continue
		}
		f := file{Path: dirs[indexes[i]] + name}
		// S_IFDIR in the file's mode.
		if i < len(modes) && modes[i]&0o170000 == 0o040000 {
			f.Dir = true
		}
		out = append(out, f)
	}
	return out
}
