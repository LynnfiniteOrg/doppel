package models

import "testing"

type checkBuildPC uint8

const (
	cbStart checkBuildPC = iota
	cbObservedStale
	cbHasBuildLock
	cbHasSnapLock
	cbBuilding
	cbPublishing
	cbDone
)

type buildLockState struct {
	c1, c2       checkBuildPC
	buildLock    uint8
	snapLock     uint8
	snapFresh    bool
	buildsRun    uint8
	c1CrashedMid bool
}

type buildLockConfig struct {
	bugNoBuildLock        bool
	bugNoRecheckAfterLock bool
	bugWrongLockOrder     bool
}

func runBuildLockModel(cfg buildLockConfig) Result[buildLockState] {
	stepCheck := func(s buildLockState, id uint8, pc checkBuildPC, set func(*buildLockState, checkBuildPC)) []Step[buildLockState] {
		var out Out[buildLockState]
		tag := "c1"
		if id == 2 {
			tag = "c2"
		}
		switch pc {
		case cbStart:
			if s.snapFresh {
				n := s
				set(&n, cbDone)
				out.Add(tag+":observe_fresh", n)
			} else {
				n := s
				set(&n, cbObservedStale)
				out.Add(tag+":observe_stale", n)
			}
		case cbObservedStale:
			if cfg.bugNoBuildLock {
				n := s
				n.buildsRun++
				set(&n, cbBuilding)
				out.Add(tag+":start_build_without_lock(BUG)", n)
			} else if cfg.bugWrongLockOrder && id == 2 {
				if s.snapLock == 0 {
					n := s
					n.snapLock = id
					set(&n, cbHasSnapLock)
					out.Add(tag+":lock_snapshot_first(BUG)", n)
				}
			} else if s.buildLock == 0 {
				n := s
				n.buildLock = id
				set(&n, cbHasBuildLock)
				out.Add(tag+":lock_build", n)
			}
		case cbHasSnapLock:
			if s.buildLock == 0 {
				n := s
				n.buildLock = id
				n.snapLock = 0
				set(&n, cbHasBuildLock)
				out.Add(tag+":lock_build_after_snap", n)
			}
		case cbHasBuildLock:
			if s.snapFresh && !cfg.bugNoRecheckAfterLock {
				n := s
				n.buildLock = 0
				set(&n, cbDone)
				out.Add(tag+":recheck_fresh_and_unlock", n)
			} else {
				n := s
				n.buildsRun++
				set(&n, cbBuilding)
				out.Add(tag+":start_build", n)
			}
		case cbBuilding:
			n := s
			set(&n, cbPublishing)
			out.Add(tag+":finish_build_wait_snap_lock", n)
			if id == 1 && !s.c1CrashedMid {
				c := s
				if c.buildLock == id {
					c.buildLock = 0
				}
				c.c1CrashedMid = true
				set(&c, cbDone)
				out.Add("c1:crash_mid_build_releases_lock", c)
			}
		case cbPublishing:
			if s.snapLock == 0 {
				n := s
				n.snapFresh = true
				if n.buildLock == id {
					n.buildLock = 0
				}
				set(&n, cbDone)
				out.Add(tag+":publish_under_snap_lock_and_unlock", n)
			}
		}
		return out
	}

	return Explore(Spec[buildLockState]{
		Initial: []buildLockState{{}},
		Next: func(s buildLockState) []Step[buildLockState] {
			var out Out[buildLockState]
			out = append(out, stepCheck(s, 1, s.c1, func(st *buildLockState, pc checkBuildPC) { st.c1 = pc })...)
			out = append(out, stepCheck(s, 2, s.c2, func(st *buildLockState, pc checkBuildPC) { st.c2 = pc })...)
			return out
		},
		Invariants: []Invariant[buildLockState]{
			{
				Name: "AtMostOneBuildWithoutCrash",
				Check: func(s buildLockState) bool {
					if s.c1CrashedMid {
						return s.buildsRun <= 2
					}
					return s.buildsRun <= 1
				},
			},
		},
		AllowTerminal: func(s buildLockState) bool {
			return s.c1 == cbDone && s.c2 == cbDone && s.buildLock == 0 && s.snapLock == 0 && s.snapFresh
		},
	})
}

func TestBuildLockModelReplaysPR63Bugs(t *testing.T) {
	replays(t, "PR #63 no-build-lock", runBuildLockModel(buildLockConfig{bugNoBuildLock: true}), "invariant", "AtMostOneBuildWithoutCrash")
	replays(t, "PR #63 missing-recheck", runBuildLockModel(buildLockConfig{bugNoRecheckAfterLock: true}), "invariant", "AtMostOneBuildWithoutCrash")
	replays(t, "reversed lock order", runBuildLockModel(buildLockConfig{bugWrongLockOrder: true}), "deadlock", deadlock)
}

func TestBuildLockModelFixedProtocolHolds(t *testing.T) {
	holds(t, "build-lock", runBuildLockModel(buildLockConfig{}), 20)
}

type readyOutcome uint8

const (
	outcomePending readyOutcome = iota
	outcomeReady
	outcomeAppExited
	outcomeAppNotReady
	outcomeRequiresIsolation
)

type readyState struct {
	inContainer      bool
	appListeningTCP  bool
	appListeningSock bool
	appExited        bool
	probeInFlight    uint8
	probeTimedOut    bool
	timedOut         bool
	outcome          readyOutcome
}

type readyConfig struct {
	bugPerRequestTimeout bool
	bugAcceptHostTCP     bool
	bugTimeoutMasksExit  bool
}

func runReadinessModel(cfg readyConfig) Result[readyState] {
	initials := []readyState{
		{inContainer: false},
		{inContainer: true},
	}
	return Explore(Spec[readyState]{
		Initial: initials,
		Next: func(s readyState) []Step[readyState] {
			if s.outcome != outcomePending {
				return nil
			}
			var out Out[readyState]
			if !s.appExited && !s.appListeningSock {
				n := s
				n.appListeningSock = true
				out.Add("app:listen_private_socket", n)
			}
			if !s.appExited && !s.appListeningTCP {
				t := s
				t.appListeningTCP = true
				out.Add("app:listen_tcp", t)
			}
			if !s.appExited {
				n := s
				n.appExited = true
				out.Add("app:exit", n)
			}
			if !s.timedOut {
				n := s
				n.timedOut = true
				out.Add("clock:ready_timeout", n)
			}

			if s.appExited {
				n := s
				if cfg.bugTimeoutMasksExit && s.timedOut {
					n.outcome = outcomeAppNotReady
					out.Add("wait:report_timeout_over_exit(BUG)", n)
				} else {
					n.outcome = outcomeAppExited
					out.Add("wait:report_app_exited", n)
				}
				return out
			}
			if s.timedOut {
				n := s
				n.outcome = outcomeAppNotReady
				out.Add("wait:report_app_not_ready", n)
				return out
			}

			usingTCPOnly := s.appListeningTCP && !s.appListeningSock
			if usingTCPOnly && !s.inContainer && !cfg.bugAcceptHostTCP {
				n := s
				n.outcome = outcomeRequiresIsolation
				out.Add("wait:refuse_exposed_host_tcp", n)
				return out
			}

			if s.appListeningSock || s.appListeningTCP {
				if s.probeInFlight > 0 && !s.probeTimedOut {
					t := s
					t.probeTimedOut = true
					out.Add("clock:slow_probe_exceeds_per_request_window", t)
				}
				if s.probeInFlight == 0 || (cfg.bugPerRequestTimeout && s.probeTimedOut && s.probeInFlight < 2) {
					n := s
					n.probeInFlight++
					n.probeTimedOut = false
					out.Add("wait:send_health_probe", n)
				}
				if s.probeInFlight > 0 {
					ok := s
					ok.probeInFlight--
					ok.outcome = outcomeReady
					out.Add("app:answer_200_ready", ok)
				}
			}
			return out
		},
		Invariants: []Invariant[readyState]{
			{
				Name:  "NoDuplicateSlowHealthProbe",
				Check: func(s readyState) bool { return s.probeInFlight <= 1 },
			},
			{
				Name: "TCPOnlyExposedNeverReady",
				Check: func(s readyState) bool {
					return !(s.outcome == outcomeReady && s.appListeningTCP && !s.appListeningSock && !s.inContainer)
				},
			},
			{
				Name: "ExitedAppNeverMisreportedAsTimeout",
				Check: func(s readyState) bool {
					return !(s.appExited && s.outcome == outcomeAppNotReady)
				},
			},
		},
		AllowTerminal: func(s readyState) bool {
			return s.outcome != outcomePending
		},
	})
}

func TestReadinessModelReplaysPR12Bugs(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  readyConfig
		want string
	}{
		{"duplicate_slow_health_probe", readyConfig{bugPerRequestTimeout: true}, "NoDuplicateSlowHealthProbe"},
		{"exposed_host_tcp_accepted", readyConfig{bugAcceptHostTCP: true}, "TCPOnlyExposedNeverReady"},
		{"exit_masked_as_timeout", readyConfig{bugTimeoutMasksExit: true}, "ExitedAppNeverMisreportedAsTimeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replays(t, "PR #12 "+tc.name, runReadinessModel(tc.cfg), "invariant", tc.want)
		})
	}
}

func TestReadinessModelFixedProtocolHolds(t *testing.T) {
	holds(t, "readiness", runReadinessModel(readyConfig{}), 40)
}
