package tools

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func openDocumentInput(path string) (*os.File, os.FileInfo, error) {
	root, relative, err := scopedPath(path)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return openRegular(root, relative)
}

// Hold the directory and, for edits, a regular input file for the duration of
// conversion. Publish only if the directory and target still match the grant.
func replaceDocument(ctx context.Context, path string, edit bool, render func(io.Writer, *os.File, os.FileInfo) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, relative, err := scopedPath(path)
	if err != nil {
		return err
	}
	defer root.Close()
	unlock := lockFile(filepath.Join(root.Name(), relative))
	defer unlock()

	dir, name := filepath.Dir(relative), filepath.Base(relative)
	if !edit {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	parent, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	dirInfo, err := parent.Stat(".")
	if err != nil {
		return err
	}

	mode := os.FileMode(0o600)
	prior, err := parent.Lstat(name)
	switch {
	case err == nil:
		if !prior.Mode().IsRegular() {
			return errors.New("document destination must be a regular file")
		}
		mode = prior.Mode().Perm()
	case edit || !errors.Is(err, os.ErrNotExist):
		return err
	}

	renderSibling := func(out io.Writer) error {
		if !edit {
			return render(out, nil, prior)
		}
		input, info, err := openRegular(parent, name)
		if err != nil {
			return err
		}
		defer input.Close()
		if !os.SameFile(prior, info) {
			return errors.New("document changed before editing")
		}
		return render(out, input, info)
	}
	check := func() error {
		currentDir, err := root.Stat(dir)
		if err != nil || !os.SameFile(dirInfo, currentDir) {
			return errors.New("document destination directory changed")
		}
		current, err := parent.Lstat(name)
		if prior == nil && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || prior == nil || !os.SameFile(prior, current) ||
			current.Mode() != prior.Mode() || current.Size() != prior.Size() || !current.ModTime().Equal(prior.ModTime()) {
			return errors.New("document destination changed")
		}
		// Keep the filesystem's write check for an existing document even
		// though the final operation is a rename in its parent directory.
		writable, err := parent.OpenFile(name, os.O_WRONLY|nonblockingRead, 0)
		if err != nil {
			return err
		}
		defer writable.Close()
		info, err := writable.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(prior, info) {
			return errors.New("document destination changed")
		}
		return nil
	}
	return writeInDirectoryAtomic(ctx, parent, name, mode, renderSibling, check)
}
