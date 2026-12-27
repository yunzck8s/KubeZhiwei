package service

import (
	"testing"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func TestSessionListScopeMatchesReadAuthorization(t *testing.T) {
	const cluster = "TST-1"
	for _, tc := range []struct {
		name          string
		owner         string
		kind          string
		allowSchedule bool
		allowAlert    bool
		want          bool
	}{
		{name: "human with historical whitespace", owner: "\u2003u-alice\t", kind: "\u3000", want: true},
		{name: "other human", owner: "u-bob"},
		{name: "unknown system kind", owner: "u-alice", kind: "legacy"},
		{name: "investigate by kind", owner: "u-alice", kind: "\tinvestigate\u00a0", allowAlert: true, want: true},
		{name: "investigate by owner", owner: "\u00a0system:investigate\u3000", allowAlert: true, want: true},
		{name: "schedule by kind takes precedence", owner: "system:investigate", kind: " schedule ", allowSchedule: true, want: true},
		{name: "schedule by owner takes precedence", owner: "\u00a0system:schedule ", kind: "investigate", allowSchedule: true, want: true},
		{name: "schedule requires schedule permission", owner: "system:schedule", kind: "investigate", allowAlert: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &store.Principal{User: store.UserSummary{ID: "\tu-alice "}}
			filter := store.SessionListFilter{EnforceRBACScope: true, OwnerUserID: p.User.ID}
			if tc.allowSchedule {
				p.PlatformPermissions = []string{"agent.schedule.read"}
				filter.AllowScheduleSessions = true
			}
			if tc.allowAlert {
				p.ClusterGrants = map[string]*store.ClusterGrant{cluster: {ClusterPermissions: []string{"alert.read"}}}
				allowed, clusters, includeEmpty := PrincipalAllowedClustersForPerm(p, "alert.read")
				filter.AllowAllInvestigate = allowed
				filter.AllowedInvestigateClusters = clusters
				filter.IncludeEmptyInvestigate = includeEmpty
			}
			sess := &AgentSession{Kind: tc.kind, OwnerUserID: tc.owner, SourceCluster: "\u3000" + cluster + "\t"}
			if got := CanPrincipalReadSession(sess, p); got != tc.want {
				t.Fatalf("read authorization = %v, want %v", got, tc.want)
			}
			if got := sessionMatchesListFilter(sess.Kind, sess.OwnerUserID, sess.SourceCluster, filter); got != tc.want {
				t.Fatalf("list scope = %v, want %v", got, tc.want)
			}
		})
	}
}
