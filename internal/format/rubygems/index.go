// SPDX-License-Identifier: EUPL-1.2

package rubygems

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxRemoteInfo bounds a proxied info file; the gems with the most versions stay under 1 MiB.
const maxRemoteInfo = 16 << 20

// infoLine is a version's line in info/<gem>: its key, runtime dependencies, then the checksum and what Ruby
// and RubyGems it needs.
func (s spec) infoLine() string {
	var deps []string
	for _, d := range s.Dependencies {
		if d.Type == ":runtime" {
			deps = append(deps, d.Name+":"+d.Requirement.String())
		}
	}
	line := s.key() + " " + strings.Join(deps, ",") + "|checksum:" + s.Checksum
	if !s.Ruby.any() {
		line += ",ruby:" + s.Ruby.String()
	}
	if !s.Rubygems.any() {
		line += ",rubygems:" + s.Rubygems.String()
	}
	return line
}

// hostedSpecs reads the specifications a hosted repository keeps, of gem name when one is given.
func hostedSpecs(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	name string,
) ([]spec, error) {
	var held []meta.Asset
	var err error
	if name == "" {
		held, err = svc.IndexedUnder(ctx, leaf, gems)
	} else {
		held, err = svc.IndexedWith(ctx, leaf, gems, "name", name)
	}
	if err != nil {
		return nil, err
	}
	specs := make([]spec, 0, len(held))
	for _, a := range held {
		var s spec
		if err := json.Unmarshal(a.Attributes, &s); err != nil {
			return nil, fmt.Errorf("gem %s in %s: %w", a.Path, leaf.Name, err)
		}
		specs = append(specs, s)
	}
	return specs, nil
}

// infoOf is info/<name> as repo serves it: the lines of its repositories, the first giving a version winning.
// hosted gives what a hosted repository holds of the gem; a proxy in failed, known to fail, is not asked again.
func infoOf(
	ctx context.Context,
	svc *core.Service,
	repo meta.Repository,
	leaves []meta.Repository,
	name string,
	hosted func(meta.Repository) ([]spec, error),
	failed map[int64]bool,
) ([]byte, error) {
	var lines []string
	seen := map[string]bool{}
	add := func(line string) {
		key, _, _ := strings.Cut(line, " ")
		if line != "" && line != "---" && !seen[key] {
			seen[key] = true
			lines = append(lines, line)
		}
	}
	if err := svc.EachOf(repo, leaves, func(leaf meta.Repository) error {
		if leaf.Type == meta.Proxy {
			if failed[leaf.ID] {
				return fmt.Errorf("%w: %s failed already", core.ErrRemote, leaf.Name)
			}
			raw, err := readCached(ctx, svc, leaf, info+name)
			if err != nil {
				return err
			}
			for line := range bytes.Lines(raw) {
				add(strings.TrimRight(string(line), "\r\n"))
			}
			return nil
		}
		specs, err := hosted(leaf)
		if err != nil {
			return err
		}
		for _, s := range specs {
			add(s.infoLine())
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("%w: no gem %s", core.ErrNotFound, name)
	}
	return []byte("---\n" + strings.Join(lines, "\n") + "\n"), nil
}

func serveInfo(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	name string,
) {
	if !validName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	leaves, err := svc.Leaves(r.Context(), repo)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	body, err := infoOf(r.Context(), svc, repo, leaves, name, func(leaf meta.Repository) ([]spec, error) {
		return hostedSpecs(r.Context(), svc, leaf, name)
	}, nil)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// serveList answers versions or names: the files of repo's proxies, then a line per gem its hosted
// repositories hold. Bundler adds a later line's versions to a gem's and keeps its checksum, so a hosted gem's
// line carries the checksum of the info file repo merges for it.
func serveList(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// Answered without a remote's list nor a hosted gem read: the lists change at every push.
	if r.Method == http.MethodHead {
		return
	}
	leaves, err := svc.Leaves(r.Context(), repo)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	var remotes []io.ReadCloser
	defer func() {
		for _, rc := range remotes {
			_ = rc.Close()
		}
	}()
	// The specifications of each hosted repository by gem, read once for every info file merged below.
	held := map[int64]map[string][]spec{}
	var names []string
	versions := map[string][]string{}
	var failed error
	// The proxies that failed, not asked again for each hosted gem's info. An info MD5 then leaves their lines
	// out, as info/<gem> does while they fail.
	down := map[int64]bool{}
	listed := map[string]bool{}
	answered := false
	for _, leaf := range leaves {
		if leaf.Type == meta.Proxy {
			c, err := svc.Get(r.Context(), leaf, p)
			switch {
			case errors.Is(err, core.ErrNotFound):
				answered = true
			case err != nil:
				failed = err
				down[leaf.ID] = true
			default:
				answered = true
				remotes = append(remotes, c.Body)
			}
			continue
		}
		answered = true
		specs, err := hostedSpecs(r.Context(), svc, leaf, "")
		if err != nil {
			svc.WriteError(w, r, err)
			return
		}
		held[leaf.ID] = map[string][]spec{}
		for _, s := range specs {
			held[leaf.ID][s.Name] = append(held[leaf.ID][s.Name], s)
			if _, ok := versions[s.Name]; !ok {
				names = append(names, s.Name)
			}
			if !listed[s.full()] {
				listed[s.full()] = true
				versions[s.Name] = append(versions[s.Name], s.key())
			}
		}
	}
	// Like a group serving a file, the list fails only when no repository answered.
	if !answered && failed != nil {
		svc.WriteError(w, r, failed)
		return
	}
	lines := make([]string, 0, len(names))
	for _, name := range names {
		if p == "names" {
			lines = append(lines, name)
			continue
		}
		body, err := infoOf(r.Context(), svc, repo, leaves, name, func(leaf meta.Repository) ([]spec, error) {
			return held[leaf.ID][name], nil
		}, down)
		if err != nil {
			svc.WriteError(w, r, err)
			return
		}
		// The compact index names an info file by its MD5, which Bundler checks: no secret rests on it.
		sum := md5.Sum(body)
		lines = append(lines, name+" "+strings.Join(versions[name], ",")+" "+hex.EncodeToString(sum[:]))
	}
	if p == "versions" {
		_, _ = io.WriteString(w, "created_at: "+time.Now().UTC().Format(time.RFC3339)+"\n")
	}
	_, _ = io.WriteString(w, "---\n")
	// A hosted gem a proxy's names list already holds is not named twice.
	listedRemotely := map[string]bool{}
	var mark func(string)
	if p == "names" {
		mark = func(line string) {
			if _, hosted := versions[line]; hosted {
				listedRemotely[line] = true
			}
		}
	}
	for _, rc := range remotes {
		if err := copyBody(w, rc, mark); err != nil {
			// The answer is on its way: cutting it lets Bundler see a failure rather than a short list.
			svc.Logger().Warn("proxied gem list broke while streamed", "repository", repo.Name, "path", p, "error", err)
			panic(http.ErrAbortHandler)
		}
	}
	for _, line := range lines {
		if p == "names" && listedRemotely[line] {
			continue
		}
		_, _ = io.WriteString(w, line+"\n")
	}
}

// copyBody writes a remote's versions or names past its header, the lines up to ---; mark, when given, sees each
// line written.
func copyBody(
	w io.Writer,
	body io.Reader,
	mark func(string),
) error {
	reader := bufio.NewReader(body)
	for {
		// A header line fits the reader's buffer: a longer one is no compact index.
		line, err := reader.ReadSlice('\n')
		switch {
		// A remote whose list has no --- line lists nothing.
		case errors.Is(err, io.EOF):
			return nil
		case errors.Is(err, bufio.ErrBufferFull):
			return fmt.Errorf("%w: a header line of the list is longer than %d bytes", core.ErrRemote, reader.Size())
		case err != nil:
			return err
		}
		if strings.TrimRight(string(line), "\r\n") == "---" {
			break
		}
	}
	last := &lastByte{w: w}
	var out io.Writer = last
	if mark != nil {
		out = &lineMarker{w: last, mark: mark}
	}
	if _, err := io.Copy(out, reader); err != nil {
		return err
	}
	// The last line, when no newline ends it.
	if lm, ok := out.(*lineMarker); ok && len(lm.partial) > 0 {
		mark(strings.TrimRight(string(lm.partial), "\r"))
	}
	// The lines written next start on a line of their own.
	if last.n > 0 && last.b != '\n' {
		_, err := io.WriteString(w, "\n")
		return err
	}
	return nil
}

// lineMarker writes to w and calls mark with each whole line written, holding only the line being written.
type lineMarker struct {
	w       io.Writer
	mark    func(string)
	partial []byte
}

func (l *lineMarker) Write(
	p []byte,
) (int, error) {
	n, err := l.w.Write(p)
	rest := p[:n]
	for {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			l.partial = append(l.partial, rest...)
			return n, err
		}
		l.mark(strings.TrimRight(string(append(l.partial, rest[:i]...)), "\r"))
		l.partial = l.partial[:0]
		rest = rest[i+1:]
	}
}

// lastByte writes to w and keeps the last byte written.
type lastByte struct {
	w io.Writer
	b byte
	n int64
}

func (l *lastByte) Write(
	p []byte,
) (int, error) {
	n, err := l.w.Write(p)
	if n > 0 {
		l.b, l.n = p[n-1], l.n+int64(n)
	}
	return n, err
}

// readCached reads what a proxy caches at p, refusing more than maxRemoteInfo rather than cutting it.
func readCached(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	p string,
) ([]byte, error) {
	c, err := svc.Get(ctx, leaf, p)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(c.Body, maxRemoteInfo+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s of %s: %w", core.ErrRemote, p, leaf.Name, err)
	}
	if len(raw) > maxRemoteInfo {
		return nil, fmt.Errorf("%w: %s of %s is larger than %d MiB", core.ErrRemote, p, leaf.Name, maxRemoteInfo>>20)
	}
	return raw, nil
}
