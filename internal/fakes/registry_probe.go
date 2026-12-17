//go:build doppel_probe

package fakes

import "github.com/LynnfiniteOrg/doppel/internal/testutil/probefake"

func init() {
	registered = append(registered, probefake.Kind)
	kinds = mustValidate(registered)
}
