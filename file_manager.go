package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	filePreviewLimit = 1 << 20
	fileUploadLimit  = 64 << 20
	fileTempPrefix   = ".papermcdash-upload-"
)

var errUnsupportedFile = errors.New("unsupported file type")

type fileManager struct {
	db            *sql.DB
	roots         map[string]*os.Root
	names         []string
	auth          *oidcAuth
	dashboardOIDC bool
	write         sync.Mutex
}

type fileEntry struct {
	Name     string    `json:"name"`
	Dir      bool      `json:"directory"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Revision string    `json:"revision,omitempty"`
	Editable bool      `json:"editable,omitempty"`
}

func openFileManager(ctx context.Context, configured string, dashboardAuth *oidcAuth) (*fileManager, error) {
	manager := &fileManager{roots: make(map[string]*os.Root), names: []string{}, auth: dashboardAuth, dashboardOIDC: dashboardAuth != nil}
	if configured == "" {
		return manager, nil
	}
	var roots map[string]string
	if err := json.Unmarshal([]byte(configured), &roots); err != nil || roots == nil {
		return nil, errors.New("PPU_FILE_ROOTS must be a JSON object mapping directory names to paths")
	}
	for name, folder := range roots {
		if !validFileName(name) || !filepath.IsAbs(folder) {
			manager.close()
			return nil, errors.New("PPU_FILE_ROOTS requires a name and an absolute path for each directory")
		}
		root, err := os.OpenRoot(folder)
		if err != nil {
			manager.close()
			return nil, fmt.Errorf("open file root %q: %w", name, err)
		}
		manager.roots[name] = root
		manager.names = append(manager.names, name)
	}
	slices.Sort(manager.names)
	if len(roots) != 0 && dashboardAuth == nil {
		var err error
		manager.auth, err = loadFileAuth(ctx)
		if err != nil {
			manager.close()
			return nil, err
		}
	}
	return manager, nil
}

func (m *fileManager) close() {
	for _, root := range m.roots {
		_ = root.Close()
	}
}

func (m *fileManager) canWrite(r *http.Request) bool {
	return m.auth.sessionRole(r) == oidcAdmin
}

func (m *fileManager) registerRoutes(mux *http.ServeMux, passwordProtected bool) {
	if m == nil {
		m = &fileManager{}
	}
	canRead := func(r *http.Request) bool {
		return passwordProtected || localCredentialRequest(r) || m.canWrite(r)
	}
	mux.HandleFunc("GET /api/files", func(w http.ResponseWriter, r *http.Request) {
		canWrite := m.auth.lookupSession(w, r) == oidcAdmin
		roots := m.names
		if !canRead(r) || roots == nil {
			roots = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"roots": roots, "configured": len(m.roots) > 0, "loginEnabled": m.auth != nil && !m.dashboardOIDC, "canWrite": canWrite,
		})
	})
	browse := func(handler func(http.ResponseWriter, *http.Request, *os.Root, string), allowed func(*http.Request) bool, message string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !allowed(r) {
				writeError(w, http.StatusForbidden, message)
				return
			}
			root, relative := m.roots[r.URL.Query().Get("root")], r.URL.Query().Get("path")
			if root == nil {
				writeError(w, http.StatusNotFound, "File root not found")
				return
			}
			if relative == "" {
				relative = "."
			}
			if !validFilePath(relative) {
				writeError(w, http.StatusBadRequest, "Invalid file path")
				return
			}
			handler(w, r, root, relative)
		}
	}
	readMessage := "Files require a local connection, dashboard password, or file admin sign-in"
	writeMessage := "Sign in as a file admin to make changes"
	mux.HandleFunc("GET /api/files/list", browse(listFiles, canRead, readMessage))
	mux.HandleFunc("GET /api/files/preview", browse(previewFile, canRead, readMessage))
	mux.HandleFunc("GET /api/files/download", browse(downloadFile, canRead, readMessage))
	mux.HandleFunc("PUT /api/files/upload", browse(m.uploadFile, m.canWrite, writeMessage))
	mux.HandleFunc("POST /api/files/folder", browse(m.createFolder, m.canWrite, writeMessage))
	for _, action := range []string{"copy", "move", "rename", "delete"} {
		mux.HandleFunc("POST /api/files/"+action, browse(m.changeEntry(action), m.canWrite, writeMessage))
	}
	mux.HandleFunc("PUT /api/files/yaml", browse(m.saveText, m.canWrite, writeMessage))
	mux.HandleFunc("POST /api/files/yaml/validate", browse(validateText, m.canWrite, writeMessage))
	mux.HandleFunc("PUT /api/files/edit", browse(m.saveText, m.canWrite, writeMessage))
	mux.HandleFunc("POST /api/files/validate", browse(validateText, m.canWrite, writeMessage))
	mux.HandleFunc("GET /api/files/versions", browse(m.fileVersions, m.canWrite, writeMessage))
	if m.auth != nil && !m.dashboardOIDC {
		mux.HandleFunc("GET /api/files/login", func(w http.ResponseWriter, r *http.Request) {
			m.auth.login(w, r, "/files")
		})
		mux.HandleFunc("GET "+fileCallbackPath, func(w http.ResponseWriter, r *http.Request) {
			destination := m.auth.createSession(w, r)
			if destination == "" {
				destination = "/files?auth=denied"
			}
			http.Redirect(w, r, destination, http.StatusSeeOther)
		})
		mux.HandleFunc("POST /api/files/logout", func(w http.ResponseWriter, r *http.Request) {
			m.auth.clearSession(w, r)
			writeJSON(w, http.StatusOK, map[string]bool{"signedOut": true})
		})
	}
}

func validFilePath(relative string) bool {
	_, err := filepath.Localize(relative)
	return err == nil && (relative == "." || !slices.ContainsFunc(strings.Split(relative, "/"), func(name string) bool {
		return !validFileName(name)
	}))
}

func validFileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\:") &&
		!strings.HasPrefix(strings.ToLower(name), fileTempPrefix) && utf8.ValidString(name) &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}

func fileInfo(root *os.Root, relative string) (os.FileInfo, error) {
	name := "."
	parts := strings.Split(relative, "/")
	for i, part := range parts {
		name = filepath.Join(name, part)
		info, err := root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errUnsupportedFile
		}
		if i == len(parts)-1 {
			return info, nil
		}
		if !info.IsDir() {
			return nil, errUnsupportedFile
		}
	}
	return nil, fs.ErrNotExist
}

func fileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errUnsupportedFile):
		writeError(w, http.StatusBadRequest, "This file type or path is unavailable")
	case errors.Is(err, fs.ErrNotExist):
		writeError(w, http.StatusNotFound, "The file or directory no longer exists")
	case errors.Is(err, syscall.EXDEV):
		writeError(w, http.StatusConflict, "Cannot move between filesystems. Use Copy and Paste instead.")
	case errors.Is(err, syscall.EROFS):
		writeError(w, http.StatusForbidden, "This folder is mounted read-only. Mount the destination folder read-write at the path used by Files.")
	case errors.Is(err, fs.ErrPermission):
		writeError(w, http.StatusForbidden, "The server denied access to this file or directory")
	default:
		writeError(w, http.StatusInternalServerError, "The file operation failed. Check the root's permissions and mount settings.")
	}
}

func (m *fileManager) createFolder(w http.ResponseWriter, r *http.Request, root *os.Root, relative string) {
	m.write.Lock()
	defer m.write.Unlock()
	if relative == "." || strings.TrimSpace(path.Base(relative)) == "" {
		writeError(w, http.StatusBadRequest, "Enter a folder name")
		return
	}
	parent, err := fileInfo(root, path.Dir(relative))
	if err != nil || !parent.IsDir() {
		fileError(w, cmp.Or(err, errUnsupportedFile))
		return
	}
	if err := root.Mkdir(filepath.FromSlash(relative), 0755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			writeError(w, http.StatusConflict, "A file or folder already has this name")
			return
		}
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"created": true})
}

func listFiles(w http.ResponseWriter, r *http.Request, root *os.Root, relative string) {
	result, err := directoryEntries(root, relative)
	if err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func directoryEntries(root *os.Root, relative string) ([]fileEntry, error) {
	info, err := fileInfo(root, relative)
	if err != nil || !info.IsDir() {
		return nil, cmp.Or(err, errUnsupportedFile)
	}
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(relative))
	if err != nil {
		return nil, err
	}
	result := make([]fileEntry, 0, len(entries))
	for _, entry := range entries {
		if !validFileName(entry.Name()) {
			continue
		}
		// Read the same metadata used for mutation checks. On Windows, directory
		// listings can still report an older timestamp after a child is created.
		name := path.Join(relative, entry.Name())
		info, err := root.Lstat(filepath.FromSlash(name))
		if err == nil && (info.Mode().IsRegular() || info.IsDir()) {
			format := editorFormat(entry.Name())
			result = append(result, fileEntry{
				Name: entry.Name(), Dir: info.IsDir(), Size: info.Size(), Modified: info.ModTime(),
				Revision: fileVersion(root, name, info, nil),
				Editable: !info.IsDir() && info.Size() <= filePreviewLimit && format != "" && format != "log",
			})
		}
	}
	slices.SortStableFunc(result, func(a, b fileEntry) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return result, nil
}

func openRegularFile(root *os.Root, relative string) (*os.File, os.FileInfo, error) {
	info, err := fileInfo(root, relative)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, cmp.Or(err, errUnsupportedFile)
	}
	local, _ := filepath.Localize(relative)
	file, err := root.Open(local)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, nil, cmp.Or(err, errUnsupportedFile)
	}
	return file, opened, nil
}

func fileVersion(root *os.Root, relative string, info os.FileInfo, digest []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q %d %d %d %x",
		root.Name(), relative, info.ModTime().UnixNano(), info.Mode(), info.Size(), digest)))
}

func previewFile(w http.ResponseWriter, r *http.Request, root *os.Root, relative string) {
	file, info, err := openRegularFile(root, relative)
	if err != nil {
		fileError(w, err)
		return
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, filePreviewLimit+utf8.UTFMax))
	if err != nil {
		fileError(w, err)
		return
	}
	truncated := len(content) > filePreviewLimit
	if truncated {
		end := filePreviewLimit
		for end > filePreviewLimit-utf8.UTFMax && !utf8.RuneStart(content[end]) {
			end--
		}
		content = content[:end]
	}
	if !utf8.Valid(content) || strings.IndexByte(string(content), 0) >= 0 {
		writeError(w, http.StatusUnsupportedMediaType, "Preview is available for UTF-8 text files")
		return
	}
	format := scriptFormat(editorFormat(relative), string(content))
	editable := !truncated && format != "" && format != "log"
	var version string
	if editable {
		digest := sha256.Sum256(content)
		version = fileVersion(root, relative, info, digest[:])
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"text": string(content), "truncated": truncated, "editable": editable, "version": version, "format": format,
	})
}

func downloadFile(w http.ResponseWriter, r *http.Request, root *os.Root, relative string) {
	file, info, err := openRegularFile(root, relative)
	if err != nil {
		fileError(w, err)
		return
	}
	defer file.Close()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(relative)}))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, path.Base(relative), info.ModTime(), file)
}

func (m *fileManager) uploadFile(w http.ResponseWriter, r *http.Request, root *os.Root, relative string) {
	if r.Header.Get("Content-Type") != "application/octet-stream" {
		writeError(w, http.StatusUnsupportedMediaType, "Expected a file upload")
		return
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(2 * time.Minute))
	_ = controller.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	m.replaceFile(w, r, root, relative, http.MaxBytesReader(w, r.Body, fileUploadLimit), false)
}

func yamlSyntaxError(text string) error {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func writeFileBodyError(w http.ResponseWriter, err error) {
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeError(w, http.StatusRequestEntityTooLarge, "The file exceeds the size limit")
		return
	}
	fileError(w, err)
}

func (m *fileManager) replaceFile(w http.ResponseWriter, r *http.Request, root *os.Root, relative string, content io.Reader, editing bool) {
	local, _ := filepath.Localize(relative)
	parent, err := fileInfo(root, path.Dir(relative))
	if err != nil || !parent.IsDir() || relative == "." {
		fileError(w, cmp.Or(err, errUnsupportedFile))
		return
	}
	temporary := filepath.Join(filepath.Dir(local), fileTempPrefix+rand.Text())
	staged, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, syscall.EROFS) && root.Name() == "/plugins" && strings.HasPrefix(relative, "update/") {
		writeError(w, http.StatusForbidden, "Plugins/update is read-only. Mount the host update folder at /plugins/update:rw for Files.")
		return
	}
	if err != nil {
		fileError(w, err)
		return
	}
	defer root.Remove(temporary)
	defer staged.Close()
	digest := sha256.New()
	if _, err := io.Copy(io.MultiWriter(staged, digest), content); err != nil {
		writeFileBodyError(w, err)
		return
	}
	if err := staged.Sync(); err != nil {
		fileError(w, err)
		return
	}

	m.write.Lock()
	defer m.write.Unlock()
	if !m.canWrite(r) {
		writeError(w, http.StatusForbidden, "The file admin session expired. Sign in again.")
		return
	}
	current, info, err := openRegularFile(root, relative)
	expected := r.Header.Get("If-Match")
	var stagedInfo os.FileInfo
	prepare := func(mode os.FileMode) error {
		if err := staged.Chmod(mode); err != nil {
			return err
		}
		var err error
		stagedInfo, err = staged.Stat()
		return cmp.Or(err, staged.Close())
	}
	if errors.Is(err, fs.ErrNotExist) {
		if expected != "" || editing {
			writeError(w, http.StatusConflict, "The destination was removed. Reopen the folder before trying again.")
			return
		}
		err = prepare(0644)
		if err == nil {
			// A hard link publishes a complete new file only if the destination is still vacant.
			err = root.Link(temporary, local)
			if errors.Is(err, fs.ErrExist) {
				writeError(w, http.StatusConflict, "The destination was created during the upload. Try again to review it.")
				return
			}
		}
	} else if err == nil {
		hash := sha256.New()
		var original bytes.Buffer
		if editing {
			_, err = io.Copy(io.MultiWriter(hash, &original), io.LimitReader(current, filePreviewLimit+1))
		} else {
			_, err = io.Copy(hash, current)
		}
		_ = current.Close()
		if err != nil {
			fileError(w, err)
			return
		}
		version := fileVersion(root, relative, info, hash.Sum(nil))
		latest, statErr := fileInfo(root, relative)
		if statErr != nil || !os.SameFile(info, latest) || info.ModTime() != latest.ModTime() || info.Size() != latest.Size() || info.Mode() != latest.Mode() {
			writeError(w, http.StatusConflict, "The destination changed during the operation. Reopen it before trying again.")
			return
		}
		if expected != "\""+version+"\"" || original.Len() > filePreviewLimit {
			if editing {
				writeError(w, http.StatusConflict, "The file changed on disk. Reopen it before saving.")
			} else {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error":    "A file already exists at this destination.",
					"conflict": fileEntry{Name: path.Base(relative), Size: info.Size(), Modified: info.ModTime()},
					"version":  version,
				})
			}
			return
		}
		err = prepare(info.Mode().Perm())
		if err == nil && editing {
			err = m.backupText(r.Context(), root.Name(), relative, original.Bytes())
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Could not back up this file. Save canceled.")
				return
			}
			latest, err = fileInfo(root, relative)
			if err != nil || !os.SameFile(info, latest) || info.ModTime() != latest.ModTime() || info.Size() != latest.Size() || info.Mode() != latest.Mode() {
				writeError(w, http.StatusConflict, "The file changed during backup. Reload it before saving.")
				return
			}
		}
		if err == nil {
			err = root.Rename(temporary, local)
		}
	}
	if err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": fileVersion(root, relative, stagedInfo, digest.Sum(nil))})
}
