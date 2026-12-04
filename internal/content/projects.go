package content

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Project is one portfolio entry from projects.json.
type Project struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Tagline        string   `json:"tagline"`
	Status         string   `json:"status"`
	Ongoing        bool     `json:"ongoing"`
	AssociatedWith string   `json:"associated_with,omitempty"`
	Link           string   `json:"link,omitempty"`
	Image          string   `json:"image"`
	ImageAlt       string   `json:"image_alt,omitempty"`
	Images         []string `json:"images,omitempty"` // extra covers; repeat posts use the least recently used one
	Description    string   `json:"description"`
	Skills         []string `json:"skills"`
	Enabled        *bool    `json:"enabled,omitempty"` // set false to keep a project out of rotation
}

func (p Project) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

// AllImages is the main image followed by the extra ones, without blanks or duplicates.
func (p Project) AllImages() []string { return imageList(append([]string{p.Image}, p.Images...)) }

func imageList(names []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// checkImageNames refuses anything but a plain file name in data/images.
func checkImageNames(where string, names []string) error {
	for _, n := range names {
		if strings.ContainsAny(n, `/\`) || strings.Contains(n, "..") {
			return fmt.Errorf("%s: image %q must be a plain file name in the images folder", where, n)
		}
	}
	return nil
}

// LoadProjects reads projects in posting order.
func LoadProjects(path string) ([]Project, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ps []Project
	if err := json.Unmarshal(data, &ps); err != nil {
		return nil, fmt.Errorf("projects: %s: %w", path, err)
	}
	seen := map[string]bool{}
	for i, p := range ps {
		if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Description) == "" {
			return nil, fmt.Errorf("projects: entry %d needs id, name and description", i)
		}
		if seen[p.ID] {
			return nil, fmt.Errorf("projects: duplicate id %q", p.ID)
		}
		seen[p.ID] = true
		if err := checkImageNames("projects: "+p.ID, p.AllImages()); err != nil {
			return nil, err
		}
	}
	return ps, nil
}
