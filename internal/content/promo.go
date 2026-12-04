package content

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Promo is the product the promo series advertises, and the angles it rotates through.
type Promo struct {
	Product PromoProduct `json:"product"`
	Angles  []PromoAngle `json:"angles"`
}

type PromoProduct struct {
	Name     string   `json:"name"`
	Tagline  string   `json:"tagline"`
	Link     string   `json:"link"`
	Image    string   `json:"image"`
	ImageAlt string   `json:"image_alt"`
	Facts    []string `json:"facts"`
}

// PromoAngle is one use case for one audience. Its facts are added to the product facts for that post.
type PromoAngle struct {
	ID       string   `json:"id"`
	Audience string   `json:"audience"`
	Angle    string   `json:"angle"`
	Facts    []string `json:"facts"`
	Images   []string `json:"images,omitempty"` // covers for this angle; none = the product image
	ImageAlt string   `json:"image_alt,omitempty"`
}

// AllImages lists the angle's covers, or the product image if it has none.
func (a PromoAngle) AllImages(p PromoProduct) []string {
	if imgs := imageList(a.Images); len(imgs) > 0 {
		return imgs
	}
	return imageList([]string{p.Image})
}

// Angle finds an angle by ID.
func (p *Promo) Angle(id string) (*PromoAngle, bool) {
	for i := range p.Angles {
		if p.Angles[i].ID == id {
			return &p.Angles[i], true
		}
	}
	return nil, false
}

// LoadPromo reads promo.json. A missing file is not an error: the promo series is simply off.
func LoadPromo(path string) (*Promo, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Promo
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("promo: %s: %w", path, err)
	}
	if strings.TrimSpace(p.Product.Name) == "" || len(p.Product.Facts) == 0 {
		return nil, fmt.Errorf("promo: %s: product needs a name and facts", path)
	}
	if !strings.HasPrefix(p.Product.Link, "https://") {
		return nil, fmt.Errorf("promo: %s: product link must start with https://", path)
	}
	if len(p.Angles) == 0 {
		return nil, fmt.Errorf("promo: %s: needs at least one angle", path)
	}
	seen := map[string]bool{}
	for i, a := range p.Angles {
		if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(a.Angle) == "" || strings.TrimSpace(a.Audience) == "" {
			return nil, fmt.Errorf("promo: angle %d needs id, audience and angle", i)
		}
		if seen[a.ID] {
			return nil, fmt.Errorf("promo: duplicate angle id %q", a.ID)
		}
		seen[a.ID] = true
		if err := checkImageNames("promo: angle "+a.ID, a.AllImages(p.Product)); err != nil {
			return nil, err
		}
	}
	return &p, nil
}
