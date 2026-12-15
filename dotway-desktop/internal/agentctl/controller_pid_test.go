package agentctl

import "testing"

func TestStatusAgentPIDRequiresRunningManagedDetail(t *testing.T) {
	cases := []struct {
		name   string
		status Status
		pid    int
		ok     bool
	}{
		{"running", Status{Service: ServiceStatus{Running: true, Detail: "pid=20548 user-session"}}, 20548, true},
		{"stopped", Status{Service: ServiceStatus{Running: false, Detail: "pid=20548 user-session"}}, 0, false},
		{"missing", Status{Service: ServiceStatus{Running: true, Detail: "user-session"}}, 0, false},
		{"zero", Status{Service: ServiceStatus{Running: true, Detail: "pid=0 user-session"}}, 0, false},
		{"invalid", Status{Service: ServiceStatus{Running: true, Detail: "pid=other user-session"}}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pid, ok := tc.status.AgentPID()
			if pid != tc.pid || ok != tc.ok {
				t.Fatalf("AgentPID()=(%d,%v), want (%d,%v)", pid, ok, tc.pid, tc.ok)
			}
		})
	}
}
