package watcher

import (
	"fmt"
	"strings"

	"github.com/distribution/reference"
	"github.com/spf13/viper"
)

// configTenantAllowedRegistries lists the only registries a shared-node
// namespace may pull images from (env QOOQ_WATCHER_TENANT_ALLOWED_REGISTRIES,
// comma-separated). Empty, the default, leaves it off.
//
// Why a list and not only the address check in checkImageRegistryAllowed:
// that check resolves the registry name, but the Docker daemon resolves it
// again when it pulls, and a name whose DNS answer changes in between
// (rebinding) passes the check and is pulled from inside the network. The
// names on this list are registries a tenant does not control the DNS of, so
// that window needs no closing for them. Names outside it are refused before
// anything is resolved.
const configTenantAllowedRegistries = "tenant.allowed_registries"

// registryAllowlist holds normalized registry domains (lower case, host or
// host:port, Docker Hub's aliases folded into docker.io). nil means off.
type registryAllowlist []string

// normalizeRegistryDomain folds a registry domain into the form the list is
// kept in. Docker Hub answers under three names; all are docker.io here.
func normalizeRegistryDomain(domain string) string {
	d := strings.ToLower(strings.TrimSpace(domain))
	switch d {
	case "index.docker.io", "registry-1.docker.io":
		return "docker.io"
	}
	return d
}

// parseAllowedRegistries validates the configured entries. Each one must be a
// bare registry domain as an image reference spells it (ghcr.io,
// registry.example.com:5000, localhost:5000): no scheme, no path, no empty
// item. A setting that is present but wrong must stop the watcher — silently
// dropping an entry would turn the list off or narrow it unnoticed.
func parseAllowedRegistries(entries []string) (registryAllowlist, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make(registryAllowlist, 0, len(entries))
	for _, raw := range entries {
		e := strings.TrimSpace(raw)
		switch {
		case e == "":
			return nil, fmt.Errorf("%s: empty entry", configTenantAllowedRegistries)
		case strings.Contains(e, "://"):
			return nil, fmt.Errorf("%s: %q: give the registry name without a scheme (e.g. ghcr.io)", configTenantAllowedRegistries, e)
		case strings.ContainsAny(e, "/@"):
			return nil, fmt.Errorf("%s: %q: give the registry name only, without a path", configTenantAllowedRegistries, e)
		}
		named, err := reference.ParseNormalizedNamed(e + "/x")
		if err != nil || normalizeRegistryDomain(reference.Domain(named)) != normalizeRegistryDomain(e) {
			return nil, fmt.Errorf("%s: %q is not a registry name (a registry needs a \".\" or a port, or is localhost)", configTenantAllowedRegistries, e)
		}
		out = append(out, normalizeRegistryDomain(e))
	}
	return out, nil
}

// readAllowedRegistries reads the setting from viper: a YAML list, or a
// comma-separated string (the env form). viper's own string-slice cast splits
// on spaces, not commas, so it is not used.
func readAllowedRegistries() (registryAllowlist, error) {
	var entries []string
	switch v := viper.Get(configTenantAllowedRegistries).(type) {
	case nil:
	case string:
		if strings.TrimSpace(v) != "" {
			entries = strings.Split(v, ",")
		}
	case []string:
		entries = v
	case []any:
		for _, e := range v {
			entries = append(entries, fmt.Sprint(e))
		}
	default:
		return nil, fmt.Errorf("%s: expected a list or a comma-separated string, got %T", configTenantAllowedRegistries, v)
	}
	return parseAllowedRegistries(entries)
}

// allows reports whether the list admits domain (an image's registry, as
// reference.Domain gives it). Off admits everything. host:port must match
// exactly: ghcr.io does not admit ghcr.io:5000.
func (a registryAllowlist) allows(domain string) bool {
	if a == nil {
		return true
	}
	d := normalizeRegistryDomain(domain)
	for _, e := range a {
		if e == d {
			return true
		}
	}
	return false
}
