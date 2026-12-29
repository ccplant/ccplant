package nativeisolation

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type aclPaths map[string]struct{}

var errACL = errors.New("cannot establish ACL-free helper paths")

func (paths aclPaths) add(path string) error {
	if !filepath.IsAbs(path) || !utf8.ValidString(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return errACL
	}
	for {
		if _, ok := paths[path]; ok {
			return nil
		}
		paths[path] = struct{}{}
		if path == "/" {
			return nil
		}
		path = filepath.Dir(path)
	}
}

// In the C locale, -n prints numeric IDs and -e lists each ACL entry on
// another line, even when an extended attribute takes the mode marker (@).
// Accept only regular files and directories with an exact matching pathname.
var plainListing = regexp.MustCompile(`^[-d][r-][w-][xsS-][r-][w-][xsS-][r-][w-][xtT-][ @] +[0-9]+ +[0-9]+ +[0-9]+ +[0-9]+ +[A-Z][a-z]{2} +[0-9]{1,2} +([0-9]{2}:[0-9]{2}|[0-9]{4}) (/.+|/)$`)

func (paths aclPaths) check() error {
	batch := make([]string, 0, 32)
	for path := range paths {
		batch = append(batch, path)
		if len(batch) == cap(batch) {
			if err := checkACLBatch(batch); err != nil {
				return err
			}
			batch = batch[:0]
		}
	}
	if len(batch) > 0 {
		return checkACLBatch(batch)
	}
	return nil
}

func checkACLBatch(batch []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ls", append([]string{"-ldne"}, batch...)...)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil || !plainACLBatch(batch, string(out)) {
		return errACL
	}
	return nil
}

func plainACLBatch(batch []string, out string) bool {
	pending := make(aclPaths, len(batch))
	for _, path := range batch {
		pending[path] = struct{}{}
	}
	for range batch {
		line, rest, ok := strings.Cut(out, "\n")
		if !ok {
			return false
		}
		fields := plainListing.FindStringSubmatch(line)
		if fields == nil {
			return false
		}
		if _, ok = pending[fields[2]]; !ok {
			return false
		}
		delete(pending, fields[2])
		out = rest
	}
	return out == "" && len(pending) == 0
}
