package orchestrator

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/globalcptc/laforge/internal/builder"
)

// accessControlCacheTTL bounds how long a build's resolved builder is reused for
// access-control questions: the answer only changes when the builder config does.
const accessControlCacheTTL = time.Minute

type accessControlEntry struct {
	b  builder.Builder
	at time.Time
}

var (
	accessControlMu    sync.Mutex
	accessControlCache = map[pgtype.UUID]accessControlEntry{}
	// accessUnsupportedNoted remembers builds that already got their one
	// access.unsupported event, so the reconciler doesn't log one every pass.
	accessUnsupportedNoted = map[pgtype.UUID]bool{}
)

// AccessControlForBuild reports whether the build's builder can open/close the
// given team's access (builder.AccessControlReporter). A build whose builder
// can't be resolved, or that doesn't implement the reporter, is treated as
// supported: the real open/close call then surfaces any error, as before.
func AccessControlForBuild(ctx context.Context, pool *pgxpool.Pool, buildID pgtype.UUID, team string) (bool, string) {
	accessControlMu.Lock()
	e, ok := accessControlCache[buildID]
	accessControlMu.Unlock()
	if !ok || time.Since(e.at) > accessControlCacheTTL {
		b, err := resolveBuilderForBuild(ctx, pool, buildID)
		if err != nil {
			return true, ""
		}
		e = accessControlEntry{b: b, at: time.Now()}
		accessControlMu.Lock()
		accessControlCache[buildID] = e
		accessControlMu.Unlock()
	}
	if r, ok := e.b.(builder.AccessControlReporter); ok {
		return r.AccessControl(team)
	}
	return true, ""
}

// noteAccessUnsupported reports whether this is the first time (per process) the
// build's unsupported access control is being noted.
func noteAccessUnsupported(buildID pgtype.UUID) bool {
	accessControlMu.Lock()
	defer accessControlMu.Unlock()
	if accessUnsupportedNoted[buildID] {
		return false
	}
	accessUnsupportedNoted[buildID] = true
	return true
}
