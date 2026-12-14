package guide

import (
	"embed"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"shephrd/internal/config"
	"shephrd/internal/fault"
)

//go:embed main.md subdriver.md worker.md background.md
var builtin embed.FS

var Roles = []string{"main", "subdriver", "worker", "background"}

const referencePrefix = "## Reference: "

// Document returns a role's guidance as configured, split into the main
// text and its reference sections, which are read on demand.
func Document(cfg *config.Config, role string) (string, map[string]string, error) {
	if !slices.Contains(Roles, role) {
		return "", nil, fault.New("usage", "role must be main, subdriver, worker or background, not %q", role)
	}
	override := cfg.Skills[role]
	if override.Invalid {
		return "", nil, fault.New("invalid_config", "skills.%s: expected one valid replace or extend path", role)
	}
	var text string
	if override.Replace != "" {
		body, err := readOverride(role, override.Replace)
		if err != nil {
			return "", nil, fault.New("invalid_config", "skills.%s.replace: %v", role, err)
		}
		text = string(body)
	} else {
		body, err := builtin.ReadFile(role + ".md")
		if err != nil {
			return "", nil, err
		}
		text = string(body)
	}
	main, sections := split(text)
	if override.Extend != "" {
		body, err := readOverride(role, override.Extend)
		if err != nil {
			return "", nil, fault.New("invalid_config", "skills.%s.extend: %v", role, err)
		}
		extra, extraSections := split(string(body))
		main = strings.TrimRight(main, "\n") + "\n\n" + strings.TrimLeft(extra, "\n")
		for name, section := range extraSections {
			sections[name] = section
		}
	}
	if len(sections) > 0 {
		names := make([]string, 0, len(sections))
		for name := range sections {
			names = append(names, name)
		}
		slices.Sort(names)
		main = strings.TrimRight(main, "\n") + fmt.Sprintf("\n\nReference sections, read on demand with `shephrd skill %s --section <name>`: %s.\n", role, strings.Join(names, ", "))
	}
	return main, sections, nil
}

func readOverride(role, path string) ([]byte, error) {
	if role != "background" {
		return os.ReadFile(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(body) || strings.TrimSpace(string(body)) == "" || strings.ContainsRune(string(body), 0) {
		return nil, fmt.Errorf("expected nonempty Markdown text")
	}
	return body, nil
}

func split(text string) (string, map[string]string) {
	sections := map[string]string{}
	parts := strings.Split(text, "\n"+referencePrefix)
	for _, part := range parts[1:] {
		name, body, _ := strings.Cut(part, "\n")
		sections[strings.TrimSpace(name)] = referencePrefix + name + "\n" + body
	}
	return parts[0], sections
}
