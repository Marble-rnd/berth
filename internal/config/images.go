package config

import (
	"fmt"
	"sort"
	"strings"
)

// ImageDef is one image of the policy: what people start. It is separate from tiers: the image names a pinned reference and the tiers it is vetted
// for (size and platform), and a person picks the image and, if they like, one of those tiers.
type ImageDef struct {
	Image string   `json:"image,omitempty"` // the reference, pinned by digest where it matters
	Tier  string   `json:"tier,omitempty"`  // the tier `berth up IMAGE` takes when none is named; must be in Tiers
	Tiers []string `json:"tiers,omitempty"` // the tiers this image is vetted for
}

// ImageName is what an image may be called.
var ImageName = TierName

// HasImages says whether the policy names any image. Without one, a lease takes its image from BERTH_IMAGE (local clusters only) and has no image name.
func (p *Policy) HasImages() bool { return p != nil && len(p.Images) > 0 }

// Image gives the definition of a named image.
func (p *Policy) Image(name string) (ImageDef, bool) {
	if p == nil {
		return ImageDef{}, false
	}
	d, ok := p.Images[name]
	return d, ok
}

// ImageNames lists the images by name.
func (p *Policy) ImageNames() []string {
	var out []string
	if p != nil {
		for n := range p.Images {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// ImageNamesFor lists the images a class may start.
func (p *Policy) ImageNamesFor(class string) []string {
	var out []string
	for _, n := range p.ImageNames() {
		if p.AllowedImage(class, n) {
			out = append(out, n)
		}
	}
	return out
}

// ChooseTier gives the tier a lease of this image runs in: the one asked for, else the image's default. A tier the image is not vetted for is refused,
// and the message lists the ones it is.
func (d ImageDef) ChooseTier(image, ask string) (string, error) {
	if ask == "" {
		return d.Tier, nil
	}
	if !contains(d.Tiers, ask) {
		return "", fmt.Errorf("image %s is not vetted for tier %s (its tiers: %s)", image, ask, strings.Join(d.Tiers, ", "))
	}
	return ask, nil
}

// lintImages returns warnings about the images: section; tiers are the tier names the policy defines.
func lintImages(images map[string]any, tiers []string) []string {
	var w []string
	for _, name := range sortedKeys(images) {
		path := "images." + name
		if !ImageName.MatchString(name) {
			w = append(w, fmt.Sprintf("image name '%s' must be lower case letters, digits and '-'", name))
		}
		m := asMap(images[name])
		w = append(w, unknownKeys(m, path, "image", "tier", "tiers")...)
		if s, _ := m["image"].(string); s == "" {
			w = append(w, path+".image must be an image reference")
		}
		list := strList(m["tiers"])
		if len(list) == 0 {
			w = append(w, path+".tiers must list the tiers this image is vetted for")
		}
		checkNames(&w, list, tiers, "tier")
		def, _ := m["tier"].(string)
		switch {
		case def == "":
			w = append(w, path+".tier is required: the tier `berth up "+name+"` takes when none is named")
		case len(list) > 0 && !contains(list, def):
			w = append(w, fmt.Sprintf("%s.tier '%s' is not in %s.tiers (%s)", path, def, path, strings.Join(list, ", ")))
		}
	}
	return w
}
