package buildgate

import (
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

// exactPinnedImage is repo:major.minor[.patch...]@sha256:<64 hex>: an exact
// version tag (at least two numeric parts, an optional variant suffix) and
// the index digest.
var exactPinnedImage = regexp.MustCompile(`^[a-z0-9./_-]+:\d+\.\d+(\.\d+)*(-[A-Za-z0-9.]+)?@sha256:[0-9a-f]{64}$`)

func TestTemporalComposeImagesArePinned(t *testing.T) {
	var doc struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(TemporalCompose, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Services) == 0 {
		t.Fatal("no services in docker-compose.temporal.yml")
	}
	for name, svc := range doc.Services {
		if !exactPinnedImage.MatchString(svc.Image) {
			t.Errorf("service %s image %q: want an exact version tag and @sha256 digest (no latest, no bare major)", name, svc.Image)
		}
	}
}
