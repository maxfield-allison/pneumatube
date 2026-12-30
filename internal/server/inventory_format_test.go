package server_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/dispatch"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestSavedInventoryRefusesUnrecognizedVMRecords(t *testing.T) {
	cfg, err := config.Load("../../examples/script-library/pneumatube.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.Profile("reviewed")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name    string
		vmText  string
		want    int
		wantErr string
	}{
		{"record without an ID", "[vm] Virtual Machines\n[vm] atlas", 0, "Unrecognized VM record on line 2"},
		{"valid record followed by malformed text", "[vm] Virtual Machines\n[vm] atlas (ID: 103)\n[vm] birch (ID: unknown)", 0, "Unrecognized VM record on line 3"},
		{"unexpected text inside the VM section", "[vm] Virtual Machines\nUnexpected footer", 0, "Unrecognized VM record on line 2"},
		{"preamble and blank lines", "Previous scan\r\n[vm] stale (ID: 100)\r\n[vm] Virtual Machines\r\n \r\n[vm] atlas (ID: 103)\r\n", 1, ""},
		{"empty VM section", "[vm] Virtual Machines\n \n", 0, ""},
		{"duplicate numeric ID", "[vm] Virtual Machines\n[vm] atlas (ID: 103)\n[vm] atlas (ID: 0103)", 1, ""},
		{"VM names with spaces, punctuation and Unicode", "[vm] Virtual Machines\n[vm] QA – north (staging)! (ID: 103)\n[vm] café [nightly] (ID: 110)", 2, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := start(t, setup{
				inventory: true, withDeno: true, scripts: profile.Scripts,
				wrapCaller: func(inner dispatch.Caller) dispatch.Caller {
					return callerFunc(func(ctx context.Context, name string, args json.RawMessage) (upstream.Result, error) {
						if name == "proxmox_get_vms" {
							value, err := json.Marshal(tt.vmText)
							return upstream.Result{Value: value}, err
						}
						return inner.CallTool(ctx, name, args)
					})
				},
			})
			session := h.connect(t, "")

			got := callSaved(t, session, map[string]any{"script": inventoryScript, "arguments": map[string]any{"include_offline": true}})

			if tt.wantErr != "" {
				if got.OK || got.Error == nil || !strings.Contains(got.Error.Message, tt.wantErr) || string(got.Result) != "null" {
					t.Fatalf("reply = %+v, want no count and error %q", got, tt.wantErr)
				}
				return
			}
			var result struct {
				VMCount *int `json:"vm_count"`
			}
			if !got.OK || json.Unmarshal(got.Result, &result) != nil || result.VMCount == nil || *result.VMCount != tt.want {
				t.Fatalf("reply = %+v, want VM count %d", got, tt.want)
			}
		})
	}
}
