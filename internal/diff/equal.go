package diff

import (
	"maps"
	"slices"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/files"
)

func SidesEqual(a, b *Side) bool {
	if !setupEqual(a.Setup, b.Setup) {
		return false
	}
	if !databaseEqual(a.Changes, b.Changes) {
		return false
	}
	if !filesEqual(a, b) {
		return false
	}
	return callsEqual(a, b)
}

func setupEqual(a, b map[string]SetupSummary) bool {
	if len(a) != len(b) {
		return false
	}
	for name, sa := range a {
		sb, ok := b[name]
		if !ok || !sameSetupSummary(sa, sb) {
			return false
		}
	}
	return true
}

func sameSetupSummary(a, b SetupSummary) bool {
	if a.TableAdded != b.TableAdded || a.TableRemoved != b.TableRemoved ||
		a.Inserted != b.Inserted || a.Updated != b.Updated || a.Deleted != b.Deleted ||
		len(a.ColumnsAdded) != len(b.ColumnsAdded) || len(a.ColumnsRemoved) != len(b.ColumnsRemoved) {
		return false
	}
	if slices.Equal(a.ColumnsAdded, b.ColumnsAdded) && slices.Equal(a.ColumnsRemoved, b.ColumnsRemoved) {
		return true
	}
	return canonical(a) == canonical(b)
}

func databaseEqual(a, b Changes) bool {
	for name, ta := range a {
		if !tableChangesEqual(ta, b[name]) {
			return false
		}
	}
	for name, tb := range b {
		if _, inA := a[name]; !inA && !tableChangesEqual(nil, tb) {
			return false
		}
	}
	return true
}

func tableChangesEqual(ta, tb *TableChanges) bool {
	na, nb := 0, 0
	if ta != nil {
		na = len(ta.Changes)
	}
	if tb != nil {
		nb = len(tb.Changes)
	}
	if na != nb {
		return false
	}
	if na == 0 {
		return true
	}
	matched := 0
	for k, xa := range ta.Changes {
		if xb, ok := tb.Changes[k]; ok && sameChangeFast(xa, xb) {
			matched++
		}
	}
	if matched == na {
		return true
	}
	counts := make(map[string]int, na-matched)
	for k, xa := range ta.Changes {
		if xb, ok := tb.Changes[k]; ok && sameChangeFast(xa, xb) {
			continue
		}
		counts[changeCanonical(xa)]++
	}
	for k, xb := range tb.Changes {
		if xa, ok := ta.Changes[k]; ok && sameChangeFast(xa, xb) {
			continue
		}
		c := changeCanonical(xb)
		if counts[c] == 0 {
			return false
		}
		counts[c]--
	}
	return true
}

func sameChangeFast(a, b Change) bool {
	return a.Kind == b.Kind && identicalObject(a.Before, b.Before) && identicalObject(a.After, b.After)
}

func changeCanonical(ch Change) string {
	value := map[string]any{"kind": ch.Kind}
	if ch.Before != nil {
		value["before"] = map[string]any(ch.Before)
	}
	if ch.After != nil {
		value["after"] = map[string]any(ch.After)
	}
	return canonical(value)
}

func filesMap(t *files.Tree) map[string]files.File {
	if t == nil {
		return nil
	}
	return t.Files
}

func filesEqual(a, b *Side) bool {
	if a.BaseFiles == b.BaseFiles {
		return maps.EqualFunc(filesMap(a.Files), filesMap(b.Files), files.File.Same)
	}
	ca, cb := fileChanges(a), fileChanges(b)
	if len(ca) != len(cb) {
		return false
	}
	for p, x := range ca {
		if !sameChange(x, cb[p]) {
			return false
		}
	}
	return true
}

func callsEqual(a, b *Side) bool {
	if slices.EqualFunc(a.Calls, b.Calls, identicalCall) {
		return true
	}
	aCalls, bCalls, _, keysA, keysB := comparableCalls(a, b, nil)
	aSec, bSec := split(aCalls), split(bCalls)
	if !itemsEqual(aSec.calls, bSec.calls) || !sameKeys(keysA.of(aSec.callsFrom), keysB.of(bSec.callsFrom), len(aSec.calls)) ||
		!itemsEqual(aSec.emails, bSec.emails) ||
		!itemsEqual(aSec.sms, bSec.sms) ||
		!itemsEqual(aSec.responses, bSec.responses) && len(new(Report).compareResponses(aSec.responses, bSec.responses, nil, a.Calls, b.Calls, nil, false)) > 0 ||
		!itemsEqual(aSec.blocked, bSec.blocked) {
		return false
	}
	for _, sec := range fakes.Sections() {
		if !itemsEqual(aSec.extra[sec.Name], bSec.extra[sec.Name]) {
			return false
		}
	}
	return true
}

func itemsEqual(a, b []map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !identicalObject(a[i], b[i]) && canonical(a[i]) != canonical(b[i]) {
			return false
		}
	}
	return true
}
