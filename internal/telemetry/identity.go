package telemetry

import (
	"regexp"
	"strings"
)

// One service can run in several environments, and what staging does must not
// change what is said about production. So the same service in another
// environment is stored as a service of its own, under a key such as
// "checkout@staging". Production, and telemetry that names no environment,
// keeps the plain name. See docs/decisions/0012-errors-versions-environments.md.

var (
	envRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,31}$`)
	serviceKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}(@[a-z0-9][a-z0-9_.-]{0,31})?$`)
)

// ServiceKey is the name a service is stored under.
func ServiceKey(service, environment string) string {
	switch environment {
	case "", "production", "prod":
		return service
	}
	return service + "@" + environment
}

// SplitServiceKey undoes ServiceKey. The environment is "" for production.
func SplitServiceKey(key string) (service, environment string) {
	service, environment, _ = strings.Cut(key, "@")
	return service, environment
}

// ValidServiceKey reports whether s could be a stored service name.
func ValidServiceKey(s string) bool { return serviceKeyRe.MatchString(s) }
