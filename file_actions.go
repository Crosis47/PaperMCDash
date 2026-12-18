package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

func (m *fileManager) changeEntry(action string) func(http.ResponseWriter, *http.Request, *os.Root, string) {
	return func(w http.ResponseWriter, r *http.Request, root *os.Root, source string) {
		if source == "." {
			writeError(w, http.StatusBadRequest, "Cannot modify a file root")
			return
		}
		m.write.Lock()
		defer m.write.Unlock()
		if !m.canWrite(r) {
			writeError(w, http.StatusForbidden, "Sign in as a file admin to make changes")
			return
		}
		info, err := fileInfo(root, source)
		if err != nil {
			fileError(w, err)
			return
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			fileError(w, errUnsupportedFile)
			return
		}
		if r.Header.Get("If-Match") != `"`+fileVersion(root, source, info, nil)+`"` {
			writeError(w, http.StatusConflict, "The item changed. Refresh the folder and try again.")
			return
		}
		if action == "delete" {
			// Remove never traverses a directory or deletes its children.
			err = root.Remove(filepath.FromSlash(source))
			if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, fs.ErrExist) {
				writeError(w, http.StatusConflict, "Only empty folders can be deleted.")
				return
			}
		} else {
			query := r.URL.Query()
			name := query.Get("name")
			dest, parent := root, path.Dir(source)
			if action == "copy" || action == "move" {
				dest = m.roots[query.Get("toRoot")]
				if action == "move" {
					if dest != root {
						writeError(w, http.StatusBadRequest, "Moves require the same file root. Use Copy and Paste between roots.")
						return
					}
					name = path.Base(source)
				}
				parent = query.Get("toPath")
				if parent == "" {
					parent = "."
				}
			}
			if dest == nil || !validFilePath(parent) || !validFileName(name) || !validFilePath(name) || strings.TrimSpace(name) == "" {
				writeError(w, http.StatusBadRequest, "Invalid destination or name")
				return
			}
			var folder os.FileInfo
			folder, err = fileInfo(dest, parent)
			if err != nil {
				fileError(w, err)
				return
			}
			if !folder.IsDir() {
				fileError(w, errUnsupportedFile)
				return
			}
			target := path.Join(parent, name)
			if info.IsDir() && root == dest && (parent == source || strings.HasPrefix(parent, source+"/")) {
				writeError(w, http.StatusBadRequest, "Cannot "+action+" a folder into itself")
				return
			}
			if err = vacant(dest, target); err == nil {
				if action == "rename" || action == "move" {
					err = root.Rename(filepath.FromSlash(source), filepath.FromSlash(target))
				} else {
					err = copyEntry(r.Context(), root, source, dest, target, info.IsDir())
				}
			}
			if errors.Is(err, fs.ErrExist) {
				writeError(w, http.StatusConflict, "A file or folder already has this name")
				return
			}
		}
		if err != nil {
			fileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func vacant(root *os.Root, name string) error {
	_, err := root.Lstat(filepath.FromSlash(name))
	if err == nil {
		return fs.ErrExist
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Stage copies under a reserved name so failed copies never appear in the list.
func copyEntry(ctx context.Context, src *os.Root, source string, dst *os.Root, target string, directory bool) error {
	temp := filepath.Join(filepath.Dir(filepath.FromSlash(target)), fileTempPrefix+rand.Text())
	if !directory {
		if err := copyRegular(ctx, src, source, dst, temp); err != nil {
			return err
		}
		defer dst.Remove(temp)
		return dst.Link(temp, filepath.FromSlash(target))
	}
	if err := dst.Mkdir(temp, 0700); err != nil {
		return err
	}
	defer dst.RemoveAll(temp)
	err := fs.WalkDir(src.FS(), source, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == source {
			return nil
		}
		// Also reject our staging directory if two configured roots overlap.
		if !validFileName(entry.Name()) || entry.Type()&fs.ModeSymlink != 0 {
			return errUnsupportedFile
		}
		out := filepath.Join(temp, filepath.FromSlash(strings.TrimPrefix(name, source+"/")))
		if entry.IsDir() {
			return dst.Mkdir(out, 0755)
		}
		return copyRegular(ctx, src, name, dst, out)
	})
	if err != nil {
		return err
	}
	if err := vacant(dst, target); err != nil {
		return err
	}
	return dst.Rename(temp, filepath.FromSlash(target))
}

func copyRegular(ctx context.Context, src *os.Root, name string, dst *os.Root, target string) error {
	in, info, err := openRegularFile(src, name)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dst.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	for remaining := info.Size(); remaining > 0; {
		if err = ctx.Err(); err != nil {
			break
		}
		var n int64
		n, err = io.CopyN(out, in, min(remaining, 8<<20))
		if err != nil {
			break
		}
		remaining -= n
	}
	closeErr := out.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = dst.Remove(target)
	}
	return err
}
