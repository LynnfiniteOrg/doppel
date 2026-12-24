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

const versionKey = hidden + "api_version"

func (f *Fake) startRequest(header string) string {
	version, _, _ := strings.Cut(header, ";")
	version = strings.TrimSpace(version)
	if !validAPIVersion(version) {
		version = ""
	}
	f.requestVersion = version
	f.highestVersion = max(f.highestVersion, version)
	return version
}

func (f *Fake) keepVersion(obj object) {
	delete(obj, versionKey)
	if f.requestVersion != "" {
		obj[versionKey] = f.requestVersion
	}
}

func (f *Fake) useVersionOf(id string) {
	f.requestVersion = str(f.data.Objects[id], versionKey)
}

func (f *Fake) eventAPIVersion(endpoint string) string {
	switch {
	case endpoint != "":
		return endpoint
	case f.requestVersion != "":
		return f.requestVersion
	case f.data.APIVersion != "":
		return f.data.APIVersion
	}
	return newestAPIVersion
}
