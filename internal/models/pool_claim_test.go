package models

import (
	"fmt"
	"testing"
)

type entryLoc uint8

const (
	locNone entryLoc = iota
	locBuilding
	locReady
	locForkA
	locForkB
	locTrash
)

type claimerPC uint8

const (
	clIdle claimerPC = iota
	clHasLock
	clOpenedHandle
	clRenamedFork
	clVerified
	clDone
)

type invPC uint8

const (
	ivIdle invPC = iota
	ivHasLock
	ivStepped
	ivDone
)

type poolState struct {
	entryLoc       entryLoc
	entryBuildGen  uint8
	snapshotGen    uint8
	snapshotStale  bool
	deletedInPlace bool

	claimer         [2]claimerPC
	claimerFork     [2]bool
	claimerUsedPool [2]bool
	claimerBuild    [2]uint8
	claimLock       uint8

	inv invPC

	stolenFork      bool
	corruptFork     bool
	wrongBuildClaim bool
}

type poolModelCfg struct {
	bugNoClaimLock    bool
	bugInPlaceDelete  bool
	bugIgnoreBuildTag bool
}

func runPoolClaimModel(cfg poolModelCfg) Result[poolState] {
	init := poolState{
		entryLoc:      locBuilding,
		entryBuildGen: 1,
		snapshotGen:   1,
	}
	return Explore(Spec[poolState]{
		Initial:   []poolState{init},
		MaxStates: 100000,
		Next: func(s poolState) []Step[poolState] {
			var out Out[poolState]

			if s.entryLoc == locBuilding && !s.deletedInPlace {
				n := s
				n.entryLoc = locReady
				out.Add("warm:finish_ready", n)
			}

			if s.snapshotGen == 1 && s.claimLock == 0 {
				rep := s
				rep.snapshotGen = 2
				out.Add("publish:replace_snapshot", rep)
			}
			if !s.snapshotStale {
				st := s
				st.snapshotStale = true
				out.Add("inputs:mutate", st)
			}

			if s.inv == ivIdle {
				if cfg.bugInPlaceDelete && s.entryLoc == locReady {
					d := s
					d.entryLoc = locNone
					d.deletedInPlace = true
					d.inv = ivDone
					out.Add("inv:delete_in_place", d)
				} else if !cfg.bugInPlaceDelete && (s.claimLock == 0 || cfg.bugNoClaimLock) {
					n := s
					if !cfg.bugNoClaimLock {
						n.claimLock = 3
					}
					n.inv = ivHasLock
					out.Add("inv:lock", n)
				}
			} else if s.inv == ivHasLock {
				n := s
				if s.entryLoc == locReady && (s.snapshotStale || s.entryBuildGen != s.snapshotGen) {
					n.entryLoc = locTrash
				}
				n.inv = ivStepped
				out.Add("inv:rename_to_trash", n)
			} else if s.inv == ivStepped {
				n := s
				if s.entryLoc == locTrash {
					n.entryLoc = locNone
				}
				n.claimLock = 0
				n.inv = ivDone
				out.Add("inv:unlock_and_remove_trash", n)
			}

			for i := range 2 {
				id := uint8(i + 1)
				label := fmt.Sprintf("c%d", i)
				ownFork := locForkA
				if i == 1 {
					ownFork = locForkB
				}
				switch s.claimer[i] {
				case clIdle:
					if !cfg.bugIgnoreBuildTag && s.snapshotStale {
						n := s
						n.claimer[i] = clDone
						out.Add(label+":skip_stale_pool_direct_clone", n)
						continue
					}
					if cfg.bugNoClaimLock {
						if s.entryLoc == locReady && (cfg.bugIgnoreBuildTag || s.entryBuildGen == s.snapshotGen) {
							n := s
							n.claimer[i] = clOpenedHandle
							out.Add(label+":open_ready_handle_unlocked", n)
						} else {
							n := s
							n.claimer[i] = clDone
							n.claimerFork[i] = true
							out.Add(label+":fallback_direct_clone", n)
						}
					} else if s.claimLock == 0 {
						n := s
						n.claimLock = id
						n.claimer[i] = clHasLock
						out.Add(label+":lock_claim", n)
					}
				case clHasLock:
					if s.entryLoc == locReady && (cfg.bugIgnoreBuildTag || s.entryBuildGen == s.snapshotGen) {
						n := s
						n.entryLoc = ownFork
						n.claimerUsedPool[i] = true
						n.claimerBuild[i] = n.entryBuildGen
						if n.entryBuildGen != n.snapshotGen || (cfg.bugIgnoreBuildTag && n.snapshotStale) {
							n.wrongBuildClaim = true
						}
						n.claimer[i] = clVerified
						n.claimLock = 0
						out.Add(label+":rename_ready_to_fork_unlock", n)
					} else {
						n := s
						n.claimLock = 0
						n.claimer[i] = clDone
						n.claimerFork[i] = true
						out.Add(label+":miss_fallback_direct_clone", n)
					}
				case clOpenedHandle:
					n := s
					if s.deletedInPlace {
						n.corruptFork = true
					}
					prev := s.entryLoc
					if prev == locForkA && s.claimerUsedPool[0] {
						n.stolenFork = true
					}
					if prev == locForkB && s.claimerUsedPool[1] {
						n.stolenFork = true
					}
					if prev != locNone && prev != locBuilding && prev != locTrash {
						n.entryLoc = ownFork
						n.claimerUsedPool[i] = true
						n.claimerBuild[i] = n.entryBuildGen
						if n.entryBuildGen != n.snapshotGen || (cfg.bugIgnoreBuildTag && n.snapshotStale) {
							n.wrongBuildClaim = true
						}
						n.claimer[i] = clVerified
					} else {
						n.claimer[i] = clDone
						n.claimerFork[i] = true
					}
					out.Add(label+":rename_via_handle", n)
				case clVerified:
					n := s
					if n.entryLoc != ownFork || n.deletedInPlace {
						n.corruptFork = true
					}
					n.claimerFork[i] = true
					n.claimer[i] = clDone
					out.Add(label+":write_fork_meta", n)
				}
			}
			return out
		},
		Invariants: []Invariant[poolState]{
			{
				Name:  "claimed_fork_never_stolen",
				Check: func(s poolState) bool { return !s.stolenFork },
			},
			{
				Name:  "claimed_fork_never_corrupted",
				Check: func(s poolState) bool { return !s.corruptFork },
			},
			{
				Name:  "wrong_build_never_claimed",
				Check: func(s poolState) bool { return !s.wrongBuildClaim },
			},
			{
				Name:  "at_most_one_claimer_uses_pooled_inode",
				Check: func(s poolState) bool { return !(s.claimerUsedPool[0] && s.claimerUsedPool[1]) },
			},
		},
		AllowTerminal: func(s poolState) bool {
			return s.claimer[0] == clDone && s.claimer[1] == clDone && s.inv == ivDone
		},
	})
}

func TestPoolClaimReplaysWindowsDoubleRenameBug(t *testing.T) {
	r := runPoolClaimModel(poolModelCfg{bugNoClaimLock: true})
	if r.Violation == nil {
		t.Fatalf("expected double-rename violation after %d states, got none", r.StatesExplored)
	}
}

func TestPoolClaimReplaysInPlaceDeleteBug(t *testing.T) {
	r := runPoolClaimModel(poolModelCfg{bugInPlaceDelete: true})
	if r.Violation == nil {
		t.Fatalf("expected in-place delete violation after %d states, got none", r.StatesExplored)
	}
}

func TestPoolClaimReplaysWrongBuildBug(t *testing.T) {
	replays(t, "wrong build claimed", runPoolClaimModel(poolModelCfg{bugIgnoreBuildTag: true}), "invariant", "wrong_build_never_claimed")
}

func TestPoolClaimFixedProtocolHolds(t *testing.T) {
	holds(t, "pool claim", runPoolClaimModel(poolModelCfg{}), 30)
}
