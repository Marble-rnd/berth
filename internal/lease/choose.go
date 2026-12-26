package lease

import (
	"fmt"
	"strings"

	"github.com/Marble-rnd/berth/internal/config"
)

// Choice is what `berth up IMAGE [--tier T]` resolves to: the image's name (empty when the policy names no images), the reference the container
// runs, and the tier that sizes and places the pod.
type Choice struct {
	ImageName string
	Ref       string
	Tier      string
	TierDef   config.TierDef
}

// Choose resolves the image and the tier of a lease against the policy and the caller's class. Nothing is created: every refusal here is the client
// saying early what admission would say later.
//
// With images in the policy, the image is named and the tier is the one asked for or the image's default; the tier must be one the image is vetted
// for. Without images (a cluster with no policy, or one that names none) there is no image name, the reference comes from BERTH_IMAGE (local clusters
// only), and the tier is the one asked for or the default of the tier list.
//
// BERTH_IMAGE on a local cluster replaces the reference only: the image and tier names still apply (the same checks, the same tier), so what a person
// tests on kind is shaped like what the cluster will run.
func (m *Manager) Choose(pr *Principal, image, askTier string) (Choice, error) {
	p := pr.Policy
	var c Choice
	if p.HasImages() {
		allowed := p.ImageNamesFor(pr.Class)
		if image == "" {
			return c, fmt.Errorf("name an image: berth up IMAGE (images: %s)", strings.Join(allowed, ", "))
		}
		def, ok := p.Image(image)
		if !ok {
			return c, fmt.Errorf("unknown image %s (images: %s)", image, strings.Join(allowed, ", "))
		}
		if !p.AllowedImage(pr.Class, image) {
			return c, fmt.Errorf("image %s is not allowed for class '%s' (images: %s)", image, pr.Class, strings.Join(allowed, ", "))
		}
		tier, err := def.ChooseTier(image, askTier)
		if err != nil {
			return c, err
		}
		c.ImageName, c.Tier, c.Ref = image, tier, def.Image
	} else {
		if image != "" {
			return c, fmt.Errorf("this cluster's policy names no images, so there is nothing to choose (the image comes from BERTH_IMAGE on a local cluster); got %q", image)
		}
		c.Tier = askTier
		if c.Tier == "" {
			c.Tier = p.DefaultTier()
		}
	}
	def, ok := p.Tier(c.Tier)
	if !ok {
		return c, fmt.Errorf("unknown tier %s (tiers: %s)", c.Tier, strings.Join(p.TierNames(), ", "))
	}
	c.TierDef = def
	if m.Image != "" {
		c.Ref = m.Image
	}
	if c.Ref == "" {
		return c, fmt.Errorf("the policy names no image: an admin sets images: in %s/%s", PolicyNamespace, PolicyName)
	}
	return c, nil
}
