// SPDX-License-Identifier: EUPL-1.2

package alpine

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"strconv"
	"strings"
)

// maxControl bounds the uncompressed signature and control streams of a package: .PKGINFO and its scripts.
const maxControl = 16 << 20

// errInvalid means a file is not a valid Alpine package: the sender is told why, unlike a failure to read it.
var errInvalid = errors.New("not an Alpine package")

// errNotAPK means a file is not made the way an Alpine package is.
var errNotAPK = fmt.Errorf("%w: a .apk holds gzipped tar streams, its control one with .PKGINFO", errInvalid)

// pkgInfo is what a package's .PKGINFO says, as APKINDEX lists it, with its checksum.
type pkgInfo struct {
	Name             string   `json:"name"`
	Version          string   `json:"version"`
	Arch             string   `json:"arch"`
	Description      string   `json:"description"`
	URL              string   `json:"url"`
	License          string   `json:"license"`
	Origin           string   `json:"origin"`
	Maintainer       string   `json:"maintainer"`
	Commit           string   `json:"commit"`
	BuildDate        int64    `json:"build_date"`
	Installed        int64    `json:"installed_size"`
	ProviderPriority string   `json:"provider_priority"`
	Depends          []string `json:"depends"`
	Provides         []string `json:"provides"`
	InstallIf        []string `json:"install_if"`
	Replaces         []string `json:"replaces"`
	// Checksum is Q1 and the base64 SHA-1 of the control stream as it is compressed, apk's C: field.
	Checksum string `json:"checksum"`
}

// counter reads r byte by byte as gzip and flate do given a ByteReader, so it knows where a gzip member ends,
// and hashes what it reads when sum is set. It keeps the first failure of r other than its end, which is no
// fault of the package.
type counter struct {
	r      *bufio.Reader
	sum    hash.Hash
	failed error
	one    [1]byte
}

func (c *counter) Read(
	p []byte,
) (int, error) {
	n, err := c.r.Read(p)
	if c.sum != nil {
		c.sum.Write(p[:n])
	}
	c.keep(err)
	return n, err
}

func (c *counter) ReadByte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil && c.sum != nil {
		c.one[0] = b
		c.sum.Write(c.one[:])
	}
	c.keep(err)
	return b, err
}

func (c *counter) keep(
	err error,
) {
	if err != nil && !errors.Is(err, io.EOF) && c.failed == nil {
		c.failed = err
	}
}

// invalid is errNotAPK for a package made wrong, or the failure to read it.
func (c *counter) invalid() error {
	if c.failed != nil {
		return fmt.Errorf("read the .apk: %w", c.failed)
	}
	return errNotAPK
}

// readPackage reads the .PKGINFO of an Alpine package: in the first gzip stream holding it, after a signature
// stream or first, the stream apk checksums.
func readPackage(
	r io.Reader,
) (pkgInfo, error) {
	c := &counter{r: bufio.NewReader(r)}
	for range 2 {
		c.sum = sha1.New()
		gz, err := gzip.NewReader(c)
		if err != nil {
			return pkgInfo{}, c.invalid()
		}
		gz.Multistream(false)
		info, found, err := readControl(gz)
		if err != nil {
			if c.failed != nil {
				return pkgInfo{}, c.invalid()
			}
			return pkgInfo{}, err
		}
		// The rest of the stream counts in the checksum: a tar cut without its end blocks, or padding.
		n, err := io.CopyN(io.Discard, gz, maxControl+1)
		if n > maxControl || (err != nil && !errors.Is(err, io.EOF)) {
			return pkgInfo{}, c.invalid()
		}
		if found {
			info.Checksum = "Q1" + base64.StdEncoding.EncodeToString(c.sum.Sum(nil))
			return info, nil
		}
	}
	return pkgInfo{}, c.invalid()
}

// readControl reads the entries of a stream, reporting the .PKGINFO it holds; a stream cut without its tar end
// blocks, as apk writes its first ones, ends without error.
func readControl(
	stream io.Reader,
) (pkgInfo, bool, error) {
	t := tar.NewReader(io.LimitReader(stream, maxControl))
	for {
		h, err := t.Next()
		switch {
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return pkgInfo{}, false, nil
		case err != nil:
			return pkgInfo{}, false, errNotAPK
		case h.Name != ".PKGINFO":
			continue
		}
		text, err := io.ReadAll(t)
		if err != nil {
			return pkgInfo{}, false, errNotAPK
		}
		info, err := parsePKGINFO(string(text))
		return info, err == nil, err
	}
}

// parsePKGINFO reads the lines key = value of a .PKGINFO, which must name the package, its version and its
// architecture.
func parsePKGINFO(
	text string,
) (pkgInfo, error) {
	var info pkgInfo
	for line := range strings.Lines(text) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		switch key {
		case "pkgname":
			info.Name = value
		case "pkgver":
			info.Version = value
		case "arch":
			info.Arch = value
		case "pkgdesc":
			info.Description = value
		case "url":
			info.URL = value
		case "license":
			info.License = value
		case "origin":
			info.Origin = value
		case "maintainer":
			info.Maintainer = value
		case "commit":
			info.Commit = value
		case "builddate", "size":
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n < 0 {
				return pkgInfo{}, fmt.Errorf("%w: the .PKGINFO gives %s %q, not a number", errInvalid, key, value)
			}
			if key == "size" {
				info.Installed = n
			} else {
				info.BuildDate = n
			}
		case "provider_priority":
			info.ProviderPriority = value
		case "depend":
			info.Depends = append(info.Depends, value)
		case "provides":
			info.Provides = append(info.Provides, value)
		case "install_if":
			info.InstallIf = append(info.InstallIf, strings.Fields(value)...)
		case "replaces":
			info.Replaces = append(info.Replaces, value)
		}
	}
	if !validName.MatchString(info.Name) || !validVersion.MatchString(info.Version) || !validArch.MatchString(info.Arch) {
		return pkgInfo{}, fmt.Errorf("%w: the .PKGINFO names no valid package, version and architecture: %q %q %q", errInvalid, info.Name, info.Version, info.Arch)
	}
	return info, nil
}

// entry is info's paragraph of APKINDEX for a package file of size bytes, its fields in apk's order.
func (info pkgInfo) entry(
	size int64,
) string {
	var b strings.Builder
	field := func(key string, value string) {
		if value != "" {
			b.WriteString(key + ":" + value + "\n")
		}
	}
	field("C", info.Checksum)
	field("P", info.Name)
	field("V", info.Version)
	field("A", info.Arch)
	field("S", strconv.FormatInt(size, 10))
	field("I", strconv.FormatInt(info.Installed, 10))
	field("T", info.Description)
	field("U", info.URL)
	field("L", info.License)
	field("o", info.Origin)
	field("m", info.Maintainer)
	field("t", strconv.FormatInt(info.BuildDate, 10))
	field("c", info.Commit)
	field("k", info.ProviderPriority)
	field("D", strings.Join(info.Depends, " "))
	field("p", strings.Join(info.Provides, " "))
	field("i", strings.Join(info.InstallIf, " "))
	field("r", strings.Join(info.Replaces, " "))
	return b.String()
}
