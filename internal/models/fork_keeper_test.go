package models

import "testing"

type scenPC uint8

const (
	scenPending scenPC = iota
	scenForked
	scenDone
	scenFailed
	scenCancelled
)

type keeperState struct {
	scen             [4]scenPC
	toFork           int8
	heldCount        int8
	liveForksV1      int8
	v1Alive          bool
	snapshotReplaced bool
	cancelled        bool
	forkedMissingV1  bool
	forkedAfterStop  bool
}

type keeperConfig struct {
	bugNoKeeper            bool
	bugReleaseOnForkFailed bool
	bugForkAfterCancel     bool
}

func scenLabel(i int) string { return "s" + string(rune('0'+i)) }

func runForkKeeperModel(cfg keeperConfig) Result[keeperState] {
	init := keeperState{
		scen:        [4]scenPC{scenForked, scenForked, scenPending, scenPending},
		toFork:      2,
		liveForksV1: 2,
		v1Alive:     true,
	}
	return Explore(Spec[keeperState]{
		Initial: []keeperState{init},
		Next: func(s keeperState) []Step[keeperState] {
			var out Out[keeperState]
			active := 0
			for i, pc := range s.scen {
				if pc != scenForked {
					continue
				}
				active++
				n := s
				n.scen[i] = scenDone
				if !cfg.bugNoKeeper && n.toFork > 0 {
					n.heldCount++
				} else {
					n.liveForksV1--
				}
				out.Add(scenLabel(i)+":finish", n)
			}

			stepPending := func(i int) {
				label := scenLabel(i)
				if s.scen[i] != scenPending || active >= 2 {
					return
				}
				if s.cancelled && !cfg.bugForkAfterCancel {
					n := s
					n.scen[i] = scenCancelled
					n.toFork--
					if n.toFork == 0 {
						n.liveForksV1 -= n.heldCount
						n.heldCount = 0
					}
					out.Add(label+":skip_on_cancel", n)
					return
				}
				ok := s
				if s.cancelled {
					ok.forkedAfterStop = true
				}
				if !s.v1Alive {
					ok.forkedMissingV1 = true
				} else {
					ok.liveForksV1++
				}
				ok.scen[i] = scenForked
				ok.toFork--
				if ok.toFork == 0 {
					ok.liveForksV1 -= ok.heldCount
					ok.heldCount = 0
				}
				out.Add(label+":fork_pinned_v1", ok)

				if !s.cancelled {
					fail := s
					fail.scen[i] = scenFailed
					fail.toFork--
					if fail.toFork == 0 || cfg.bugReleaseOnForkFailed {
						fail.liveForksV1 -= fail.heldCount
						fail.heldCount = 0
					}
					out.Add(label+":fork_failed", fail)
				}
			}
			stepPending(2)
			if s.scen[2] != scenPending {
				stepPending(3)
			}

			if !s.snapshotReplaced {
				n := s
				n.snapshotReplaced = true
				out.Add("other:replace_snapshot_v1_to_v2", n)
			}
			if s.snapshotReplaced && s.v1Alive && s.liveForksV1 == 0 {
				n := s
				n.v1Alive = false
				out.Add("collector:delete_unreferenced_retired_v1", n)
			}
			if !s.cancelled && (s.scen[2] == scenPending || s.scen[3] == scenPending) {
				n := s
				n.cancelled = true
				out.Add("user:ctrl_c", n)
			}
			return out
		},
		Invariants: []Invariant[keeperState]{
			{
				Name:  "PinnedBuildSurvivesUntilAllForked",
				Check: func(s keeperState) bool { return !s.forkedMissingV1 },
			},
			{
				Name:  "NoForkAfterCancel",
				Check: func(s keeperState) bool { return !s.forkedAfterStop },
			},
			{
				Name:  "NonNegativeCounters",
				Check: func(s keeperState) bool { return s.liveForksV1 >= 0 && s.heldCount >= 0 && s.toFork >= 0 },
			},
		},
		AllowTerminal: func(s keeperState) bool {
			for _, pc := range s.scen {
				if pc != scenDone && pc != scenFailed && pc != scenCancelled {
					return false
				}
			}
			return s.liveForksV1 == 0 && s.heldCount == 0
		},
	})
}

func TestForkKeeperModelReplaysPR55Bugs(t *testing.T) {
	replays(t, "PR #55 no-keeper", runForkKeeperModel(keeperConfig{bugNoKeeper: true}), "invariant", "PinnedBuildSurvivesUntilAllForked")
	replays(t, "PR #55 release-on-failed-fork", runForkKeeperModel(keeperConfig{bugReleaseOnForkFailed: true}), "invariant", "PinnedBuildSurvivesUntilAllForked")
	replays(t, "PR #55 post-cancel fork", runForkKeeperModel(keeperConfig{bugForkAfterCancel: true}), "invariant", "NoForkAfterCancel")
}

func TestForkKeeperModelFixedProtocolHolds(t *testing.T) {
	holds(t, "forkKeeper", runForkKeeperModel(keeperConfig{}), 50)
}
