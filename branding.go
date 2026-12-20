package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const maxLogoSize = 1 << 20

var (
	dashboardPage = themedPage("index.html")
	accentHex     = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

// Apply the saved palette before the browser waits for any external assets.
// HTML normalizes line endings before checking the inline script's CSP hash.
var appearanceScript, appearancePolicy = func() (template.JS, string) {
	source, err := webFiles.ReadFile("web/appearance.js")
	if err != nil {
		panic(err)
	}
	script := strings.ReplaceAll(string(source), "\r\n", "\n")
	hash := sha256.Sum256([]byte(script))
	return template.JS(script), "; script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) + "'"
}()

func themedPage(name string) *template.Template {
	page := template.New(name).Funcs(template.FuncMap{"appearance": func() template.JS { return appearanceScript }})
	return template.Must(page.ParseFS(webFiles, "web/"+name))
}

type branding struct {
	name, stylesheet, logoType string
	logo                       []byte
}

func loadBranding() branding {
	brand := branding{name: strings.TrimSpace(os.Getenv("PPU_BRAND_NAME"))}
	if accent := strings.TrimSpace(os.Getenv("PPU_BRAND_ACCENT")); accent != "" {
		if accentHex.MatchString(accent) {
			brand.stylesheet = accentStylesheet(accent)
		} else {
			log.Print("PPU_BRAND_ACCENT must be a #RRGGBB color. Using the default accent.")
		}
	}
	if path := os.Getenv("PPU_BRAND_LOGO"); path != "" {
		logo, contentType, err := readBrandLogo(path)
		if err != nil {
			log.Printf("PPU_BRAND_LOGO: %v. Using the default icon.", err)
		} else {
			brand.logo, brand.logoType = logo, contentType
		}
	}
	return brand
}

func readBrandLogo(path string) ([]byte, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxLogoSize {
		return nil, "", errors.New("logo must be a regular file of at most 1 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	logo, err := io.ReadAll(io.LimitReader(file, maxLogoSize+1))
	if err != nil {
		return nil, "", err
	}
	if len(logo) > maxLogoSize {
		return nil, "", errors.New("logo must be at most 1 MiB")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(logo))
	if err != nil || (format != "png" && format != "jpeg") {
		return nil, "", errors.New("logo must be a PNG or JPEG image")
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > 1024 || config.Height > 1024 {
		return nil, "", errors.New("logo dimensions must be between 1 and 1024 pixels per side")
	}
	if _, _, err := image.Decode(bytes.NewReader(logo)); err != nil {
		return nil, "", fmt.Errorf("invalid logo image: %w", err)
	}
	return logo, "image/" + format, nil
}

func accentStylesheet(accent string) string {
	value, _ := strconv.ParseUint(accent[1:], 16, 24)
	red, green, blue := int(value>>16), int(value>>8&255), int(value&255)
	lightRed, lightGreen, lightBlue := red, green, blue
	text, hoverTint := "#000", "#fff"
	if relativeLuminance(red, green, blue) < 0.1791 {
		text, hoverTint = "#fff", "#000"
	}
	// Adjust link colors for contrast while keeping the configured button fill.
	for relativeLuminance(red, green, blue) < 0.28 {
		red += (256 - red) / 2
		green += (256 - green) / 2
		blue += (256 - blue) / 2
	}
	for relativeLuminance(lightRed, lightGreen, lightBlue) > 0.11 {
		lightRed = lightRed * 4 / 5
		lightGreen = lightGreen * 4 / 5
		lightBlue = lightBlue * 4 / 5
	}
	return fmt.Sprintf(`:root {
  --brand-accent-on-dark: #%02x%02x%02x;
  --brand-accent-on-light: #%02x%02x%02x;
  --brand-accent-fill: %s;
  --brand-accent-text: %s;
  --brand-accent-hover: color-mix(in srgb, var(--brand-accent-fill) 84%%, %s);
}
`, red, green, blue, lightRed, lightGreen, lightBlue, accent, text, hoverTint)
}

func relativeLuminance(red, green, blue int) float64 {
	linear := func(channel int) float64 {
		value := float64(channel) / 255
		if value <= 0.04045 {
			return value / 12.92
		}
		return math.Pow((value+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(red) + 0.7152*linear(green) + 0.0722*linear(blue)
}

func (brand branding) displayName() string {
	if brand.name == "" {
		return appName
	}
	return brand.name
}

func (brand branding) registerRoutes(mux *http.ServeMux, auth *oidcAuth, notifications *notifier, ai bool) {
	data := struct {
		AI               bool
		Name             string
		CustomAccent     bool
		CustomLogo       bool
		OIDC             bool
		ReadOnly         bool
		SMTPEnabled      bool
		DiscordDMEnabled bool
		MariaEnabled     bool
		SchemaEnabled    bool
		SMSEnabled       bool
		EditorNonce      string
		Page             string
	}{
		AI: ai, Name: brand.displayName(), CustomAccent: brand.stylesheet != "", CustomLogo: len(brand.logo) > 0, OIDC: auth != nil,
		SMTPEnabled:      notifications != nil && notifications.enabled("smtp"),
		DiscordDMEnabled: notifications != nil && notifications.enabled("discord_dm"),
		MariaEnabled:     notifications != nil && notifications.maria != nil,
		SchemaEnabled:    notifications != nil && notifications.maria != nil && (auth != nil || notifications.basic),
		SMSEnabled:       notifications != nil && notifications.enabled("sms"),
	}
	for route, name := range map[string]string{
		"GET /updates/history": "history",
		"GET /{$}":             "dashboard",
		"GET /updates":         "dashboard",
		"GET /database":        "database",
		"GET /network":         "network",
		"GET /plugins":         "plugins",
		"GET /repositories":    "repositories",
		"GET /notifications":   "notifications",
		"GET /logs":            "logs",
		"GET /errors":          "errors",
		"GET /sources":         "sources",
		"GET /console":         "console",
		"GET /assistant":       "assistant",
		"GET /investigations":  "investigations",
	} {
		if (name == "assistant" || name == "investigations") && !ai {
			continue
		}
		pageData := data
		if name == "database" && !data.MariaEnabled {
			continue
		}
		pageData.Page = name
		var adminPage, viewerPage bytes.Buffer
		if err := dashboardPage.ExecuteTemplate(&adminPage, "index.html", pageData); err != nil {
			panic(err)
		}
		if auth != nil {
			pageData.ReadOnly = true
			if err := dashboardPage.ExecuteTemplate(&viewerPage, "index.html", pageData); err != nil {
				panic(err)
			}
		}
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			page := &adminPage
			if auth != nil && auth.sessionRole(r) != oidcAdmin {
				page = &viewerPage
			}
			_, _ = w.Write(page.Bytes())
		})
	}
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) {
		filesData := data
		filesData.Page = "files"
		filesData.ReadOnly = auth != nil && auth.sessionRole(r) != oidcAdmin
		filesData.EditorNonce = rand.Text()
		var page bytes.Buffer
		if err := dashboardPage.ExecuteTemplate(&page, "index.html", filesData); err != nil {
			log.Printf("Render Files page: %v", err)
			http.Error(w, "Could not load Files", http.StatusInternalServerError)
			return
		}
		policy := w.Header().Get("Content-Security-Policy")
		w.Header().Set("Content-Security-Policy", policy+"; style-src 'self' 'nonce-"+filesData.EditorNonce+"'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page.Bytes())
	})
	if data.CustomAccent {
		mux.HandleFunc("GET /branding.css", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = io.WriteString(w, brand.stylesheet)
		})
	}
	if data.CustomLogo {
		mux.HandleFunc("GET /branding-logo", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", brand.logoType)
			_, _ = w.Write(brand.logo)
		})
	}
}
