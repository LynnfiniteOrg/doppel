package models

import "testing"

type runPC uint8

const (
	runUnjoined runPC = iota
	runJoined
	runInSetup
	runAfterSetup
	runInApp
	runDone
)

type checkoutState struct {
	runs      [3]runPC
	expected  int8
	settingUp bool
	apps      int8
}

type checkoutConfig struct {
	bugForgetLeaveOnFailure bool
	bugSetupIgnoresApps     bool
}

func runCheckoutModel(cfg checkoutConfig) Result[checkoutState] {
	return Explore(Spec[checkoutState]{
		Initial: []checkoutState{{}},
		Next: func(s checkoutState) []Step[checkoutState] {
			var out Out[checkoutState]
			for i := 0; i < 3; i++ {
				tag := string(rune('0' + i))
				switch s.runs[i] {
				case runUnjoined:
					n := s
					n.runs[i] = runJoined
					n.expected++
					out.Add("r"+tag+":join", n)
				case runJoined:
					canSetup := !s.settingUp && (cfg.bugSetupIgnoresApps || s.apps == 0)
					if canSetup {
						n := s
						n.runs[i] = runInSetup
						n.settingUp = true
						out.Add("r"+tag+":enter_setup", n)
					}
					fail := s
					fail.runs[i] = runDone
					if !cfg.bugForgetLeaveOnFailure {
						fail.expected--
					}
					out.Add("r"+tag+":fail_before_setup", fail)
				case runInSetup:
					n := s
					n.runs[i] = runAfterSetup
					n.settingUp = false
					n.expected--
					out.Add("r"+tag+":exit_setup", n)
				case runAfterSetup:
					if s.expected == 0 {
						n := s
						n.runs[i] = runInApp
						n.apps++
						out.Add("r"+tag+":enter_app", n)
					}
				case runInApp:
					n := s
					n.runs[i] = runDone
					n.apps--
					out.Add("r"+tag+":exit_app", n)
				}
			}
			return out
		},
		Invariants: []Invariant[checkoutState]{
			{
				Name: "SetupExclusiveWithSetupAndApps",
				Check: func(s checkoutState) bool {
					inSetup := 0
					inApp := 0
					for _, pc := range s.runs {
						if pc == runInSetup {
							inSetup++
						}
						if pc == runInApp {
							inApp++
						}
					}
					return inSetup <= 1 && (inSetup == 0 || inApp == 0)
				},
			},
			{
				Name: "CountersMatchState",
				Check: func(s checkoutState) bool {
					return s.expected >= 0 && s.apps >= 0
				},
			},
		},
		AllowTerminal: func(s checkoutState) bool {
			for _, pc := range s.runs {
				if pc != runDone {
					return false
				}
			}
			return s.expected == 0 && !s.settingUp && s.apps == 0
		},
	})
}

func TestCheckoutModelReplaysPR55Bugs(t *testing.T) {
	replays(t, "missing leave()", runCheckoutModel(checkoutConfig{bugForgetLeaveOnFailure: true}), "deadlock", deadlock)
	replays(t, "setup/app overlap", runCheckoutModel(checkoutConfig{bugSetupIgnoresApps: true}), "invariant", "SetupExclusiveWithSetupAndApps")
}

func TestCheckoutModelFixedProtocolHolds(t *testing.T) {
	holds(t, "checkout coordinator", runCheckoutModel(checkoutConfig{}), 30)
}
