package envvars

import "strings"

const (
	Snapshot    = "DOPPEL_SNAPSHOT"
	Fork        = "DOPPEL_FORK"
	Run         = "DOPPEL_RUN"
	Clock       = "DOPPEL_CLOCK"
	ClockBase   = "DOPPEL_CLOCK_BASE"
	ClockStepMS = "DOPPEL_CLOCK_STEP_MS"
	ClockFile   = "DOPPEL_CLOCK_FILE"
	Seed        = "DOPPEL_SEED"
	Streams     = "DOPPEL_STREAMS"
	WindowsShim = "DOPPEL_WINDOWS_SHIM"
	FilesDir    = "DOPPEL_FILES_DIR"
	Port        = "DOPPEL_PORT"
	AppURL      = "DOPPEL_APP_URL"
	AppSocket   = "DOPPEL_APP_SOCKET"
	Control     = "DOPPEL_CONTROL"
	ControlDir  = "DOPPEL_CONTROL_DIR"

	AppPublicURL    = "DOPPEL_APP_PUBLIC_URL"
	OutboundAppHost = "DOPPEL_OUTBOUND_APP_HOST"

	StateDir    = "DOPPEL_STATE_DIR"
	SQLitePath  = "DOPPEL_SQLITE_PATH"
	DatabaseURL = "DOPPEL_DATABASE_URL"
	PGHost      = "DOPPEL_PG_HOST"
	PGPort      = "DOPPEL_PG_PORT"
	PGUser      = "DOPPEL_PG_USER"
	PGDatabase  = "DOPPEL_PG_DATABASE"

	OutboundProxy   = "DOPPEL_OUTBOUND_PROXY"
	OutboundRoutes  = "DOPPEL_OUTBOUND_ROUTES"
	HTTPProxy       = "HTTP_PROXY"
	HTTPSProxy      = "HTTPS_PROXY"
	HTTPProxyLower  = "http_proxy"
	HTTPSProxyLower = "https_proxy"
	NoProxy         = "NO_PROXY"
	NoProxyLower    = "no_proxy"
)

var AllFixed = []string{
	Snapshot, Fork, Run, Clock, ClockBase, ClockStepMS, ClockFile, Seed, Streams, FilesDir, Port, AppURL, AppSocket, Control, ControlDir,
	StateDir, SQLitePath, DatabaseURL, PGHost, PGPort, PGUser, PGDatabase,
	OutboundProxy, OutboundRoutes, HTTPProxy, HTTPSProxy, HTTPProxyLower, HTTPSProxyLower, NoProxy, NoProxyLower,
	"TMPDIR", "TEMP", "TMP", "PYTHONHASHSEED", WindowsShim,
}

func IsAppHost(key string) bool {
	return key == AppPublicURL || key == OutboundAppHost
}

var fixedGenerated = func() map[string]bool {
	m := make(map[string]bool, len(AllFixed))
	for _, k := range AllFixed {
		m[k] = true
	}
	return m
}()

func HTTPFakeURL(name string) string {
	return "DOPPEL_FAKE_" + strings.ToUpper(name) + "_URL"
}

func IsGenerated(httpFakeNames []string, key string) bool {
	if fixedGenerated[key] {
		return true
	}
	for _, name := range httpFakeNames {
		if key == HTTPFakeURL(name) {
			return true
		}
	}
	return false
}
