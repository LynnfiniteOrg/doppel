package stripe

import (
	"regexp"
	"strings"
	"time"
)

const newestAPIVersion = "2026-12-16.endive"

var apiVersionForm = regexp.MustCompile(`^\d{4}-\d\d-\d\d(\.[a-z]+)?$`)

func validAPIVersion(v string) bool {
	if !apiVersionForm.MatchString(v) {
		return false
	}
	_, err := time.Parse(time.DateOnly, v[:len(time.DateOnly)])
	return err == nil
}

func (f *Fake) noteAPIVersion(header string) {
	if f.versionSeen {
		return
	}
	version, _, _ := strings.Cut(header, ";")
	if version = strings.TrimSpace(version); validAPIVersion(version) {
		f.data.APIVersion, f.versionSeen = version, true
	}
}

func (f *Fake) eventAPIVersion(endpoint string) string {
	switch {
	case endpoint != "":
		return endpoint
	case f.data.APIVersion != "":
		return f.data.APIVersion
	}
	return newestAPIVersion
}
