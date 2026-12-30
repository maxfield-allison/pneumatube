package preview

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxSnapshotFactsBytes bounds the local snapshot projection.
	MaxSnapshotFactsBytes = 64 * 1024
	snapshotPolicy        = "proxmox-qemu-snapshot-preflight-v1"
	// These adapter-specific names label the facts and intent in the report.
	snapshotConfigTool = "proxmox_get_vm_config"
	snapshotListTool   = "proxmox_list_snapshots"
	snapshotCreateTool = "proxmox_write_create_snapshot"
)

var (
	snapshotTargetPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)
	snapshotNodePattern   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	snapshotVMIDPattern   = regexp.MustCompile(`^[1-9][0-9]{2,8}$`)
	snapshotNamePattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,39}$`)
)

type snapshotTarget struct {
	Target string `json:"target"`
	Node   string `json:"node"`
	VMID   string `json:"vmid"`
}

type snapshotGuest struct {
	snapshotTarget
	VMType string `json:"vm_type"`
}

type snapshotConfig struct {
	snapshotGuest
	Name     string `json:"name"`
	Digest   string `json:"digest"`
	Lock     string `json:"lock"`
	Complete bool   `json:"complete"`
}

type snapshotList struct {
	snapshotGuest
	Names    []string `json:"names"`
	Complete bool     `json:"complete"`
}

type snapshotFacts struct {
	Config    snapshotConfig `json:"config"`
	Snapshots snapshotList   `json:"snapshots"`
}

// Snapshot checks a local, sanitized projection of two Proxmox reads and reports the first
// snapshot intent. It takes no tool client and uses the evidence as supplied by the caller.
func Snapshot(data []byte, session, name string) (Report, error) {
	if !validSnapshotText(session) {
		return Report{}, errors.New("snapshot preview requires a printable session ID of at most 128 bytes")
	}
	if !snapshotNamePattern.MatchString(name) || strings.EqualFold(name, "current") {
		return Report{}, errors.New("invalid snapshot name: use a letter followed by up to 39 letters, digits, underscores or hyphens, and avoid current")
	}
	facts, err := parseSnapshotFacts(data)
	if err != nil {
		return Report{}, err
	}
	if err := checkSnapshotFacts(facts, name); err != nil {
		return Report{}, err
	}
	return snapshotReport(facts, session, name)
}

func parseSnapshotFacts(data []byte) (snapshotFacts, error) {
	if len(data) > MaxSnapshotFactsBytes || !utf8.Valid(data) {
		return snapshotFacts{}, errors.New("snapshot facts must be UTF-8 JSON within the input size limit")
	}
	fields, err := requiredSnapshotFields(data, "config", "snapshots")
	if err != nil {
		return snapshotFacts{}, fmt.Errorf("invalid snapshot facts: %w", err)
	}
	if _, err := requiredSnapshotFields(fields["config"], "target", "node", "vmid", "vm_type", "name", "digest", "lock", "complete"); err != nil {
		return snapshotFacts{}, fmt.Errorf("invalid config observation: %w", err)
	}
	if _, err := requiredSnapshotFields(fields["snapshots"], "target", "node", "vmid", "vm_type", "names", "complete"); err != nil {
		return snapshotFacts{}, fmt.Errorf("invalid snapshots observation: %w", err)
	}
	var facts snapshotFacts
	if err := json.Unmarshal(data, &facts); err != nil {
		return snapshotFacts{}, errors.New("snapshot facts contain a field with the wrong JSON type")
	}
	// Snapshot names are a set. Sorting makes the report independent of upstream ordering.
	slices.Sort(facts.Snapshots.Names)
	return facts, nil
}

func requiredSnapshotFields(data []byte, keys ...string) (map[string]json.RawMessage, error) {
	fields, err := decodeObject(data)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		value, present := fields[key]
		if !present || bytes.Equal(value, []byte("null")) {
			return nil, fmt.Errorf("%s is required and must have a value", key)
		}
	}
	if len(fields) != len(keys) {
		return nil, errors.New("unexpected field in snapshot facts")
	}
	return fields, nil
}

func checkSnapshotFacts(facts snapshotFacts, name string) error {
	config, snapshots := facts.Config, facts.Snapshots
	if !config.Complete || !snapshots.Complete {
		return errors.New("snapshot preview requires complete config and snapshot observations")
	}
	if config.snapshotGuest != snapshots.snapshotGuest {
		return errors.New("config and snapshot observations identify different guests")
	}
	if config.VMType != "qemu" || !snapshotTargetPattern.MatchString(config.Target) ||
		!snapshotNodePattern.MatchString(config.Node) || !snapshotVMIDPattern.MatchString(config.VMID) {
		return errors.New("snapshot preview requires a QEMU guest with a target alias, node label and decimal string VMID")
	}
	if !validSnapshotText(config.Name) {
		return errors.New("config observation requires a printable guest name of at most 128 bytes")
	}
	if sum, err := hex.DecodeString(config.Digest); err != nil || len(sum) != 20 {
		return errors.New("config observation requires a 40-digit hexadecimal Proxmox digest")
	}
	if config.Lock != "" {
		return errors.New("config observation reports a lock; snapshot preview requires an unlocked guest")
	}
	for i, observed := range snapshots.Names {
		if !snapshotNamePattern.MatchString(observed) {
			return errors.New("snapshot observation contains an invalid name")
		}
		if i > 0 && observed == snapshots.Names[i-1] {
			return errors.New("snapshot observation contains a duplicate name")
		}
		if observed == name {
			return errors.New("the proposed snapshot name already exists")
		}
	}
	return nil
}

// ValidSession reports whether value can bind a preview to a session: printable UTF-8 of at most
// 128 bytes with no surrounding space. Fixture and snapshot previews use the same rule.
func ValidSession(value string) bool { return validSnapshotText(value) }

func validSnapshotText(value string) bool {
	return value != "" && len(value) <= 128 && utf8.ValidString(value) && value == strings.TrimSpace(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) })
}

func snapshotReport(facts snapshotFacts, session, name string) (Report, error) {
	configRead, err := snapshotRead(1, snapshotConfigTool, facts.Config.snapshotTarget, facts.Config)
	if err != nil {
		return Report{}, err
	}
	snapshotsRead, err := snapshotRead(2, snapshotListTool, facts.Snapshots.snapshotGuest, facts.Snapshots)
	if err != nil {
		return Report{}, err
	}
	args, err := json.Marshal(struct {
		snapshotGuest
		SnapName string `json:"snapname"`
		VMState  bool   `json:"vmstate"`
	}{snapshotGuest: facts.Config.snapshotGuest, SnapName: name, VMState: false})
	if err != nil {
		return Report{}, fmt.Errorf("encoding snapshot intent: %w", err)
	}
	report := Report{
		Session: session, Policy: snapshotPolicy, Reads: []Read{configRead, snapshotsRead},
		Intent:       &Intent{Order: 3, Name: snapshotCreateTool, Args: args},
		Continuation: "unknown", WritesExecuted: 0, Authority: "none",
	}
	bound, err := json.Marshal(report)
	if err != nil {
		return Report{}, fmt.Errorf("encoding snapshot digest input: %w", err)
	}
	report.Digest = digest(bound)
	return report, nil
}

func snapshotRead(order int, tool string, args, observation any) (Read, error) {
	input, err := json.Marshal(args)
	if err != nil {
		return Read{}, fmt.Errorf("encoding snapshot read arguments: %w", err)
	}
	result, err := json.Marshal(observation)
	if err != nil {
		return Read{}, fmt.Errorf("encoding snapshot observation: %w", err)
	}
	return Read{Order: order, Name: tool, ArgsSHA256: digest(input), ResultSHA256: digest(result)}, nil
}
