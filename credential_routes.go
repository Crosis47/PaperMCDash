package main

import (
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"slices"
	"strings"
)

func (store *credentialStore) handler(passwordProtected bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !passwordProtected && !localCredentialRequest(r) {
			writeError(w, http.StatusForbidden, "Source credentials require a local connection or a dashboard password")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			id := r.PathValue("provider")
			if !slices.ContainsFunc(credentialProviders, func(provider credentialProvider) bool { return provider.id == id }) {
				writeError(w, http.StatusNotFound, "Unknown source provider")
				return
			}
			var input struct {
				Secret string `json:"secret"`
			}
			if r.Method == http.MethodPut {
				contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if contentType != "application/json" {
					writeError(w, http.StatusUnsupportedMediaType, "Expected a JSON request")
					return
				}
				decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
					writeError(w, http.StatusBadRequest, "Invalid credential request")
					return
				}
				input.Secret = strings.TrimSpace(input.Secret)
				if !validCredential(input.Secret) {
					writeError(w, http.StatusBadRequest, "Enter a key or token without spaces")
					return
				}
			}
			if err := store.save(r.Context(), id, input.Secret); err != nil {
				writeError(w, http.StatusInternalServerError, "Could not update the source credential")
				return
			}
			store.live.publish("credentials")
		}
		statuses, err := store.statuses(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Could not read source credential settings")
			return
		}
		writeJSON(w, http.StatusOK, map[string][]credentialStatus{"providers": statuses})
	})
}

func localCredentialRequest(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(peer).IsLoopback() {
		return false
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}
