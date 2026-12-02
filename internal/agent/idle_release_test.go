package agent

import (
	"os/exec"
	"testing"
	"time"
)

// startIdleTestServer stands a managed server up on a long-lived process.
func startIdleTestServer(t *testing.T) *managedServer {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	cmd := exec.Command(sh, "-c", "sleep 30")
	configureManagedServerCmd(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sh: %v", err)
	}
	srv := &managedServer{cmd: cmd, exited: make(chan struct{})}
	go func() {
		srv.waitErr = cmd.Wait()
		close(srv.exited)
	}()
	t.Cleanup(srv.shutdown)
	return srv
}

// A run waiting on a decision or on the forge's checks holds no agent
// process: ReleaseIdle reaches every managed server through the wrappers a
// run's agent is built from, and stops it.
func TestReleaseIdleStopsEveryManagedServerThroughTheRunsWrappers(t *testing.T) {
	opencodeServer := startIdleTestServer(t)
	rovodevServer := startIdleTestServer(t)
	lateServer := startIdleTestServer(t)
	opencode := &opencodeAgent{bin: "opencode", server: opencodeServer}
	rovodev := &rovodevAgent{bin: "acli", server: rovodevServer}
	late := &opencodeAgent{bin: "opencode", server: lateServer}
	primary := NewFallback([]Agent{opencode, &claudeAgent{}})
	runAgent := WithSteering(WithReviewRoles(primary, ReviewRoles{
		Reviewer: RoundedRole{Agent: rovodev, Late: late, LateFrom: 2},
	}), t.TempDir())

	ReleaseIdle(runAgent)

	for name, srv := range map[string]*managedServer{"opencode": opencodeServer, "rovodev": rovodevServer, "later-round opencode": lateServer} {
		select {
		case <-srv.exited:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s server still runs after ReleaseIdle", name)
		}
	}
	// The next turn starts a new server, as after a refused connection.
	if opencode.server != nil || rovodev.server != nil || late.server != nil {
		t.Fatal("a released agent still holds its server, so its next turn would not start a new one")
	}
}

// An agent that keeps no process between turns is left as it is.
func TestReleaseIdleLeavesAnAgentWithoutAServerAlone(t *testing.T) {
	ReleaseIdle(nil)
	ReleaseIdle(&claudeAgent{})
	ReleaseIdle(&opencodeAgent{bin: "opencode"})
}
