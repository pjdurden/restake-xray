package snapshot

import (
	"errors"
	"fmt"
	"math/big"
)

// Validate rejects a snapshot that is well-formed but empty where it matters, so
// a scan that silently found nothing is never published as "no exposure". One
// LRT with nothing restaked is a legitimate reading; all of them at once is not.
func Validate(s Snapshot) error {
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if s.SchemaVersion != SchemaVersion {
		fail("schema version %d, want %d", s.SchemaVersion, SchemaVersion)
	}
	if s.Block == 0 || s.Timestamp == 0 {
		fail("block %d / timestamp %d not set", s.Block, s.Timestamp)
	}
	backed := false
	for _, l := range s.Graph.LRTs {
		n, ok := new(big.Int).SetString(l.Restaked, 10)
		if !ok {
			fail("%s: restaked %q is not an integer", l.Symbol, l.Restaked)
			continue
		}
		backed = backed || n.Sign() > 0
	}
	if !backed {
		fail("no LRT has any restaked backing")
	}
	edges := 0
	for _, o := range s.Graph.Operators {
		edges += len(o.AVSs)
	}
	if edges == 0 {
		fail("no operator -> AVS edges (%d operators); was the AVSDirectory log scan cut short?", len(s.Graph.Operators))
	}
	for _, inv := range s.Invariants {
		if !inv.OK {
			fail("invariant %s failed for %s: %s", inv.Name, inv.LRT, inv.Detail)
		}
	}
	return errors.Join(errs...)
}
