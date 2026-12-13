package main

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	maxJarBytes      = 512 << 20
	maxMetadataBytes = 256 << 10
)

type Plugin struct {
	Key          string            `json:"key,omitempty"`
	Filename     string            `json:"filename"`
	Size         int64             `json:"size"`
	Modified     time.Time         `json:"modified"`
	SHA256       string            `json:"sha256,omitempty"`
	SHA512       string            `json:"sha512,omitempty"`
	Descriptor   string            `json:"descriptor,omitempty"`
	Name         string            `json:"name,omitempty"`
	Version      string            `json:"version,omitempty"`
	Main         string            `json:"main,omitempty"`
	Description  string            `json:"description,omitempty"`
	Website      string            `json:"website,omitempty"`
	DevURL       string            `json:"devUrl,omitempty"`
	APIVersion   string            `json:"apiVersion,omitempty"`
	Authors      []string          `json:"authors,omitempty"`
	Contributors []string          `json:"contributors,omitempty"`
	Required     []string          `json:"required,omitempty"`
	Optional     []string          `json:"optional,omitempty"`
	LoadBefore   []string          `json:"loadBefore,omitempty"`
	Provides     []string          `json:"provides,omitempty"`
	Libraries    []string          `json:"libraries,omitempty"`
	Commands     []string          `json:"commands,omitempty"`
	Permissions  []string          `json:"permissions,omitempty"`
	Manifest     map[string]string `json:"manifest,omitempty"`
	Maven        []string          `json:"maven,omitempty"`
	Issues       []string          `json:"issues,omitempty"`
	Duplicate    bool              `json:"duplicate,omitempty"`
	Match        *Match            `json:"match,omitempty"`
	Suggestions  []Source          `json:"suggestions,omitempty"`
	Choice       *Source           `json:"choice,omitempty"`
	Release      *Release          `json:"release,omitempty"`
	ReleaseState string            `json:"releaseState,omitempty"`
	Sources      []SourceListing   `json:"sources,omitempty"`
}

type descriptor struct {
	Name         string   `yaml:"name"`
	Version      string   `yaml:"version"`
	Main         string   `yaml:"main"`
	Description  string   `yaml:"description"`
	Website      string   `yaml:"website"`
	DevURL       string   `yaml:"dev-url"`
	APIVersion   string   `yaml:"api-version"`
	Author       string   `yaml:"author"`
	Authors      []string `yaml:"authors"`
	Contributors []string `yaml:"contributors"`
	Depend       []string `yaml:"depend"`
	SoftDepend   []string `yaml:"softdepend"`
	LoadBefore   []string `yaml:"loadbefore"`
	Provides     []string `yaml:"provides"`
	Libraries    []string `yaml:"libraries"`
	Dependencies map[string]map[string]struct {
		Required *bool `yaml:"required"`
	} `yaml:"dependencies"`
}

func scanPlugins(ctx context.Context, directory string) ([]Plugin, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := fsReadDir(root)
	if err != nil {
		return nil, err
	}
	plugIns := make([]Plugin, 0)
	nameCounts := make(map[string]int)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".jar") || entry.IsDir() {
			continue
		}
		plugin := Plugin{Filename: entry.Name()}
		if !entry.Type().IsRegular() {
			plugin.Issues = []string{"JAR is not a regular file"}
		} else if err := inspectJar(ctx, root, &plugin); err != nil {
			plugin.Issues = append(plugin.Issues, err.Error())
		}
		if plugin.Name != "" {
			nameCounts[strings.ToLower(plugin.Name)]++
		}
		plugIns = append(plugIns, plugin)
	}
	for i := range plugIns {
		plugin := &plugIns[i]
		if nameCounts[strings.ToLower(plugin.Name)] > 1 {
			plugin.Duplicate = true
			plugin.Issues = append(plugin.Issues, "Another JAR declares the same plugin name")
		}
	}
	slices.SortStableFunc(plugIns, func(a, b Plugin) int {
		return strings.Compare(strings.ToLower(displayName(a)), strings.ToLower(displayName(b)))
	})
	return plugIns, ctx.Err()
}

func fsReadDir(root *os.Root) ([]os.DirEntry, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.ReadDir(-1)
}

func displayName(plugin Plugin) string {
	if plugin.Name != "" {
		return plugin.Name
	}
	return plugin.Filename
}

func inspectJar(ctx context.Context, root *os.Root, plugin *Plugin) error {
	file, err := root.Open(plugin.Filename)
	if err != nil {
		return errors.New("JAR could not be opened")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("JAR metadata could not be read")
	}
	plugin.Size, plugin.Modified = info.Size(), info.ModTime()
	if info.Size() > maxJarBytes {
		return errors.New("JAR exceeds the 512 MiB scan limit")
	}
	if err := inspectJarMetadata(file, info.Size(), plugin); err != nil {
		return err
	}
	hash256, hash512 := sha256.New(), sha512.New()
	output := io.MultiWriter(hash256, hash512)
	buffer := make([]byte, 128<<10)
	for remaining := info.Size(); remaining > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		size := min(remaining, int64(len(buffer)))
		if _, err := io.ReadFull(file, buffer[:size]); err != nil {
			return errors.New("JAR changed or could not be read during the scan")
		}
		_, _ = output.Write(buffer[:size])
		remaining -= size
	}
	after, err := file.Stat()
	if err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return errors.New("JAR changed during the scan")
	}
	identity := sha256.Sum256([]byte(strings.ToLower(plugin.Name) + "\x00" + plugin.Main))
	plugin.Key = hex.EncodeToString(identity[:])
	plugin.SHA256 = hex.EncodeToString(hash256.Sum(nil))
	plugin.SHA512 = hex.EncodeToString(hash512.Sum(nil))
	return nil
}

func inspectJarMetadata(file io.ReaderAt, size int64, plugin *Plugin) error {
	jar, err := zip.NewReader(file, size)
	if err != nil {
		return errors.New("JAR is not a readable ZIP archive")
	}

	files := make(map[string]*zip.File)
	for _, member := range jar.File {
		switch {
		case member.Name == "plugin.yml", member.Name == "paper-plugin.yml", member.Name == "META-INF/MANIFEST.MF":
			if files[member.Name] != nil {
				return fmt.Errorf("JAR contains duplicate %s entries", member.Name)
			}
			files[member.Name] = member
		case len(plugin.Maven) < 12 && strings.HasPrefix(member.Name, "META-INF/maven/") && strings.HasSuffix(member.Name, "/pom.properties"):
			coordinates := strings.Split(member.Name, "/")
			if len(coordinates) == 5 {
				plugin.Maven = append(plugin.Maven, coordinates[2]+":"+coordinates[3])
			}
		}
	}
	for _, name := range []string{"paper-plugin.yml", "plugin.yml"} {
		if member := files[name]; member != nil {
			plugin.Descriptor = name
			if err := readDescriptor(member, plugin); err != nil {
				return err
			}
			break
		}
	}
	if member := files["META-INF/MANIFEST.MF"]; member != nil {
		if content, err := readMetadata(member); err == nil {
			plugin.Manifest = readManifest(string(content))
		} else {
			plugin.Issues = append(plugin.Issues, "Manifest could not be read")
		}
	}
	if plugin.Descriptor == "" {
		return errors.New("No Paper or Bukkit plugin descriptor found")
	}
	if plugin.Name == "" || plugin.Main == "" || plugin.Version == "" {
		return errors.New("Plugin descriptor is missing its name, version, or main class")
	}

	return nil
}

func readMetadata(member *zip.File) ([]byte, error) {
	if member.UncompressedSize64 > maxMetadataBytes {
		return nil, errors.New("metadata exceeds size limit")
	}
	reader, err := member.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxMetadataBytes+1))
	if len(data) > maxMetadataBytes {
		return nil, errors.New("metadata exceeds size limit")
	}
	return data, err
}

func readDescriptor(member *zip.File, plugin *Plugin) error {
	data, err := readMetadata(member)
	if err != nil {
		return fmt.Errorf("could not read %s", member.Name)
	}
	var doc struct {
		descriptor  `yaml:",inline"`
		Commands    map[string]yaml.Node `yaml:"commands"`
		Permissions map[string]yaml.Node `yaml:"permissions"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s contains invalid plugin metadata", member.Name)
	}
	plugin.Name, plugin.Version, plugin.Main = strings.TrimSpace(doc.Name), strings.TrimSpace(doc.Version), strings.TrimSpace(doc.Main)
	plugin.Description, plugin.Website, plugin.APIVersion = doc.Description, strings.TrimSpace(doc.Website), doc.APIVersion
	plugin.DevURL = strings.TrimSpace(doc.DevURL)
	plugin.Authors, plugin.Contributors = doc.Authors, doc.Contributors
	if doc.Author != "" && !slices.Contains(plugin.Authors, doc.Author) {
		plugin.Authors = append(plugin.Authors, doc.Author)
	}
	plugin.Required, plugin.Optional = doc.Depend, doc.SoftDepend
	plugin.LoadBefore, plugin.Provides, plugin.Libraries = doc.LoadBefore, doc.Provides, doc.Libraries
	for _, dependencies := range doc.Dependencies {
		for name, dependency := range dependencies {
			if dependency.Required == nil || *dependency.Required {
				plugin.Required = append(plugin.Required, name)
			} else {
				plugin.Optional = append(plugin.Optional, name)
			}
		}
	}
	for name := range doc.Commands {
		plugin.Commands = append(plugin.Commands, name)
	}
	for name := range doc.Permissions {
		plugin.Permissions = append(plugin.Permissions, name)
	}
	for _, list := range []*[]string{&plugin.Required, &plugin.Optional, &plugin.Commands, &plugin.Permissions} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
	return nil
}

func readManifest(content string) map[string]string {
	fields := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(content))
	scanner.Buffer(make([]byte, 4096), maxMetadataBytes)
	var key string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			break
		}
		if strings.HasPrefix(line, " ") {
			if key != "" {
				fields[key] += line[1:]
			}
			continue
		}
		name, value, _ := strings.Cut(line, ": ")
		key = strings.ToLower(name)
		switch key {
		case "implementation-title", "implementation-version", "implementation-vendor", "implementation-url", "build-jdk", "build-jdk-spec", "git-commit", "git-commit-id", "build-number", "scm-url":
			fields[key] = value
		default:
			key = ""
		}
	}
	return fields
}
