package workspaceindex

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
)

const IndexRulesPath = ".contenox/index.include"

//go:embed index.include
var defaultIndexRules []byte

type pathRules []gitignore.Pattern

func parseRules(data []byte) pathRules {
	var rules pathRules
	for _, raw := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rules = append(rules, gitignore.ParsePattern(line, nil))
	}
	return rules
}

func (rules pathRules) match(rel string, isDir bool) gitignore.MatchResult {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := len(rules) - 1; i >= 0; i-- {
		if match := rules[i].Match(parts, isDir); match != gitignore.NoMatch {
			return match
		}
	}
	return gitignore.NoMatch
}

func readRules(dir *os.Root, path string) (pathRules, error) {
	info, err := dir.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, fmt.Errorf("expected a regular file of up to 1 MiB at %s", path)
	}
	data, err := readRegularFile(dir, path, info, 1<<20)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("unexpected binary data in %s", path)
	}
	return parseRules(data), nil
}

func gitignoreFor(dir *os.Root, rel string) (pathRules, error) {
	rules, err := readRules(dir, filepath.Join(rel, ".gitignore"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return rules, err
}

// Publish a complete starter file without replacing a user's (even empty) file.
func seedRules(dir *os.Root) error {
	name := ".index-include-" + rand.Text()
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer dir.Remove(name)
	_, err = f.Write(defaultIndexRules)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	err = dir.Link(name, "index.include")
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}

func workspaceRules(dir *os.Root) (pathRules, error) {
	info, err := dir.Lstat(".contenox")
	if errors.Is(err, fs.ErrNotExist) {
		err = dir.Mkdir(".contenox", 0750)
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			return parseRules(defaultIndexRules), nil
		}
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, err = dir.Lstat(".contenox")
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("expected a workspace directory at .contenox")
	}
	config, err := dir.OpenRoot(".contenox")
	if err != nil {
		return nil, err
	}
	defer config.Close()
	rules, err := readRules(config, "index.include")
	if !errors.Is(err, fs.ErrNotExist) {
		return rules, err
	}
	if err = seedRules(config); err != nil {
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			return parseRules(defaultIndexRules), nil
		}
		return nil, err
	}
	return readRules(config, "index.include")
}

func SeedIndexRules(root string) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	_, err = workspaceRules(dir)
	return err
}
