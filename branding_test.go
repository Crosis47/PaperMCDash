package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitialDashboardView(t *testing.T) {
	handler := (&dashboard{}).routes("")
	for _, name := range []string{"dashboard", "plugins", "logs", "repositories", "sources", "console", "files"} {
		path, view := "/"+name, name
		if name == "dashboard" {
			path, view = "/", "updates"
		}
		if name == "plugins" {
			view = "inventory"
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		html := rec.Body.String()
		if !strings.Contains(html, `data-page="`+name+`"`) ||
			!strings.Contains(html, `<main id="`+view+`-view" class="layout">`) ||
			strings.Count(html, `<main `) != strings.Count(html, `class="layout" hidden>`)+1 ||
			!strings.Contains(html, `id="nav-`+name+`" href="`+path+`" aria-current="page"`) {
			t.Errorf("wrong initial view or navigation for %s", path)
		}
	}
}

func TestAppearanceBeforeStyles(t *testing.T) {
	handler := (&dashboard{}).routes("")
	for _, path := range []string{"/", "/updates", "/sources", "/console", "/files"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		head, _, _ := strings.Cut(rec.Body.String(), `<link rel="stylesheet"`)
		_, inline, _ := strings.Cut(head, "<script>")
		script, _, closed := strings.Cut(inline, "</script>")
		hash := sha256.Sum256([]byte(script))
		if !closed || !strings.Contains(script, "papermcdash.appearance") ||
			!strings.Contains(rec.Header().Get("Content-Security-Policy"), "'sha256-"+base64.StdEncoding.EncodeToString(hash[:])+"'") {
			t.Errorf("%s missing authorized appearance script before styles", path)
		}
	}
}

func TestBrandingRoutes(t *testing.T) {
	var logo bytes.Buffer
	if err := png.Encode(&logo, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	logoPath := filepath.Join(t.TempDir(), "logo.png")
	if err := os.WriteFile(logoPath, logo.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, display, accent, logo, escaped string
		customAccent, customLogo             bool
	}{
		{name: "defaults", escaped: appName},
		{name: "custom", display: `Copper & <Ridge>`, accent: "#132456", logo: logoPath, escaped: "Copper &amp; &lt;Ridge&gt;", customAccent: true, customLogo: true},
		{name: "invalid accent", accent: "#123; color: red", logo: logoPath, escaped: appName, customLogo: true},
		{name: "missing logo", accent: "#79b8ff", logo: logoPath + ".missing", escaped: appName, customAccent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PPU_BRAND_NAME", tc.display)
			t.Setenv("PPU_BRAND_ACCENT", tc.accent)
			t.Setenv("PPU_BRAND_LOGO", tc.logo)
			handler := (&dashboard{branding: loadBranding()}).routes("")
			get := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				return rec
			}
			for _, path := range []string{"/", "/updates", "/sources", "/console"} {
				res := get(path)
				html := res.Body.String()
				if res.Code != http.StatusOK || !strings.Contains(html, "<title>"+tc.escaped+"</title>") || strings.Count(html, `class="brand-name">`+tc.escaped+`</span>`) != 2 {
					t.Errorf("%s did not render the expected display name", path)
				}
				if strings.Contains(html, `href="/branding.css"`) != tc.customAccent || strings.Contains(html, `src="/branding-logo"`) != tc.customLogo || strings.Contains(html, `class="brand-icon"`) == tc.customLogo {
					t.Errorf("%s did not render the expected accent and logo", path)
				}
				icon := "/icon.png"
				if tc.customLogo {
					icon = "/branding-logo"
				}
				if !strings.Contains(html, `<link rel="icon" href="`+icon+`">`) {
					t.Errorf("%s did not render the expected browser icon", path)
				}
			}
			css := get("/branding.css")
			if tc.customAccent {
				if css.Code != http.StatusOK || css.Header().Get("Content-Type") != "text/css; charset=utf-8" || !strings.Contains(css.Body.String(), "--brand-accent-fill: "+tc.accent+";") {
					t.Error("custom accent stylesheet missing or invalid")
				}
			} else if css.Code != http.StatusNotFound {
				t.Errorf("unused custom accent route returned %d", css.Code)
			}
			image := get("/branding-logo")
			if tc.customLogo {
				if image.Code != http.StatusOK || image.Header().Get("Content-Type") != "image/png" || !bytes.Equal(image.Body.Bytes(), logo.Bytes()) {
					t.Error("custom logo missing or invalid")
				}
			} else if image.Code != http.StatusNotFound {
				t.Errorf("unused custom logo route returned %d", image.Code)
			}
		})
	}
}
