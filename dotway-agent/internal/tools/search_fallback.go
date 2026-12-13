package tools

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

type limitedSearchError struct {
	sync.Mutex
	b strings.Builder
}

func (b *limitedSearchError) Write(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	n := len(p)
	if b.b.Len() < 4096 {
		_, _ = b.b.Write(p[:min(len(p), 4096-b.b.Len())])
	}
	return n, nil
}
func (b *limitedSearchError) String() string { b.Lock(); defer b.Unlock(); return b.b.String() }

// The fallback is intentionally portable: bounded memory, no symlink following.
// It does not interpret nested .gitignore files or ripgrep-specific regex syntax.
func runFallbackSearch(ctx context.Context, s *searchSession, root *os.Root, rel, pattern string, literal, ignoreCase, hidden bool, filePattern string, contextLines int) {
	matcher, err := filenameMatcher(pattern, literal, ignoreCase)
	if err != nil {
		s.setStatus("FAILED", err.Error())
		return
	}
	var contentRE *regexp.Regexp
	if s.Kind == "content" && !literal {
		expression := pattern
		if ignoreCase {
			expression = "(?i)" + expression
		}
		contentRE, err = regexp.Compile(expression)
		if err != nil {
			s.setStatus("FAILED", err.Error())
			return
		}
	}
	matches := func(line string) bool {
		if contentRE != nil {
			return contentRE.MatchString(line)
		}
		want := pattern
		if ignoreCase {
			line, want = strings.ToLower(line), strings.ToLower(want)
		}
		return strings.Contains(line, want)
	}
	capped := false
	err = fs.WalkDir(root.FS(), filepath.ToSlash(rel), func(path string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path != filepath.ToSlash(rel) && (e.Name() == ".git" || e.Name() == "node_modules" || (!hidden && strings.HasPrefix(e.Name(), "."))) {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		if filePattern != "" {
			ok := false
			for _, g := range splitFilePatterns(filePattern) {
				match, matchErr := filepath.Match(g, e.Name())
				if matchErr != nil {
					return matchErr
				}
				if match {
					ok = true
				}
			}
			if !ok {
				return nil
			}
		}
		display := filepath.Join(root.Name(), filepath.FromSlash(path))
		if s.Kind == "files" {
			if matcher(e.Name()) {
				if !s.add(display) {
					capped = true
					return fs.SkipAll
				}
				if s.exactFileHit(display) {
					return fs.SkipAll
				}
			}
			return nil
		}
		f, _, err := openRegular(root, filepath.FromSlash(path))
		if err != nil {
			return err
		}
		defer f.Close()
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 64*1024), 1024*1024)
		type contextLine struct {
			number int
			text   string
		}
		before := make([]contextLine, 0, contextLines)
		number, after, lastEmitted := 0, 0, 0
		emit := func(n int, text string) bool {
			if n <= lastEmitted {
				return true
			}
			lastEmitted = n
			if len(text) > 8192 {
				text = text[:8192] + " [line preview bounded]"
			}
			return s.add(fmt.Sprintf("%s:%d:%s", display, n, text))
		}
		for scan.Scan() {
			if err := ctx.Err(); err != nil {
				return err
			}
			number++
			text := strings.TrimSuffix(scan.Text(), "\r")
			// Match ripgrep's default binary-file exclusion.
			if strings.ContainsRune(text, 0) {
				return nil
			}
			if matches(text) {
				for _, line := range before {
					if !emit(line.number, line.text) {
						capped = true
						return fs.SkipAll
					}
				}
				if !emit(number, text) {
					capped = true
					return fs.SkipAll
				}
				after = contextLines
			} else if after > 0 {
				if !emit(number, text) {
					capped = true
					return fs.SkipAll
				}
				after--
			}
			if contextLines > 0 {
				if len(before) == contextLines {
					copy(before, before[1:])
					before = before[:len(before)-1]
				}
				before = append(before, contextLine{number, text[:min(len(text), 8192)]})
			}
		}
		return scan.Err()
	})
	if capped {
		s.setStatus("COMPLETED", "")
		return
	}
	if ctx.Err() != nil {
		s.setStatus("STOPPED", "")
		return
	}
	if err != nil {
		s.setStatus("FAILED", err.Error())
		return
	}
	s.setStatus("COMPLETED", "")
}
