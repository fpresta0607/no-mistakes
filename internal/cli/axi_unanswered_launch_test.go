package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/paths"
)

// A start that got no reply used to end on "did not reply within 30s" alone,
// so the caller polled status for minutes to learn whether its run existed
// (#563). The no-reply path now reads the launch nonce's run on a connection
// of its own and says plainly whether the run exists.
func TestClaimUnansweredLaunchSaysWhetherTheRunExists(t *testing.T) {
	for _, test := range []struct {
		name     string
		receipt  *ipc.LaunchReceipt
		claimErr string
		want     string
	}{
		{name: "the run exists", receipt: &ipc.LaunchReceipt{RunID: "late-run"}},
		{name: "no run exists", want: `no run exists for launch nonce "held", and re-running this command with the same --launch-nonce never creates a second run`},
		{name: "the claim fails", claimErr: "claim refused", want: "whether it created a run is unknown: claim refused"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			socketRoot, err := os.MkdirTemp("", "nm-unanswered-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(socketRoot) })
			socket := paths.WithRoot(socketRoot).Socket()
			server := ipc.NewServer()
			server.Handle(ipc.MethodClaimLaunchReceipt, func(context.Context, json.RawMessage) (interface{}, error) {
				if test.claimErr != "" {
					return nil, errors.New(test.claimErr)
				}
				return &ipc.ClaimLaunchReceiptResult{Receipt: test.receipt}, nil
			})
			if err := server.Listen(socket); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- server.ServeReady() }()
			t.Cleanup(func() {
				server.Close()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("fixture IPC server did not stop")
				}
			})
			startErr := errors.New("daemon start_fresh_run did not reply within 15m0s")

			// Act
			client, receipt, err := claimUnansweredLaunch(socket, "held", startErr, func(client *ipc.Client) (*ipc.LaunchReceipt, error) {
				var result ipc.ClaimLaunchReceiptResult
				if err := client.Call(ipc.MethodClaimLaunchReceipt, &ipc.ClaimLaunchReceiptParams{LaunchNonce: "held"}, &result); err != nil {
					return nil, err
				}
				return result.Receipt, nil
			})
			if client != nil {
				t.Cleanup(func() { _ = client.Close() })
			}

			// Assert
			if test.receipt != nil {
				if err != nil || receipt == nil || receipt.RunID != test.receipt.RunID || client == nil {
					t.Fatalf("claim of an existing run = (%v, %+v, %v), want its receipt on a fresh connection", client, receipt, err)
				}
				return
			}
			if err == nil || client != nil || receipt != nil || !errors.Is(err, startErr) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("unanswered start = (%v, %+v, %v), want an error that keeps the missed reply and says %q", client, receipt, err, test.want)
			}
		})
	}
}
