package main

import (
	"context"
	"crypto/sha1" //nolint:gosec // git's own blob object id, not a security hash
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"buildgate/internal/memory"
	"buildgate/internal/release"
	"buildgate/internal/run"
	"buildgate/internal/sandbox"
)

// baselineCheckPassedMarker is the file a passed -baseline-check leaves in
// its own data dir (finishRunWorkflow), which finishBaselineCheck reads to
// tell a passed check from one that ended without a verdict.
const baselineCheckPassedMarker = "baseline-check-passed"

// baselinePassedDir is where, inside the operator's data dir, the records of
// passed baseline checks live: baseline-checks/passed/<repo key>.json.
const baselinePassedDir = "passed"

// baselineFailedDir is where the record of each repository's last failed
// baseline check lives: baseline-checks/failed/<repo key>.json.
const baselineFailedDir = "failed"

// baselineRecord is the durable record that a repository's verify and
// full-suite commands passed in the sandbox at one commit. It is current
// for a later HEAD only while that HEAD carries the same .factory.yml and
// AGENTS.md blobs: the files that decide which commands run and how.
type baselineRecord struct {
	Repository       string `json:"repository"`
	Commit           string `json:"commit"`
	FactoryYMLBlob   string `json:"factory_yml_blob"`
	AgentsBlob       string `json:"agents_blob"`
	VerifyCommand    string `json:"verify_command"`
	FullSuiteCommand string `json:"full_suite_command"`
	// VerifyResult and FullSuiteResult are what the check printed for each
	// command: "passed in 1m2s". The onboarding pull request quotes them.
	VerifyResult    string `json:"verify_result,omitempty"`
	FullSuiteResult string `json:"full_suite_result,omitempty"`
	CheckedAt       string `json:"checked_at"`
	// PeakMemoryBytes is the largest sandbox memory reading over the check's
	// runs (page cache included); 0 when none was recorded.
	PeakMemoryBytes uint64 `json:"peak_memory_bytes,omitempty"`
	// Excluded is the tests or modules the committed .factory.yml lists as
	// deselected by its verify_command because they fail on the base commit
	// in the sandbox (factoryYMLExcluded); set by onboarding.
	Excluded []string `json:"excluded,omitempty"`
}

// failedBaselineRecord is the record of a baseline check that failed on the
// verify or full-suite command (run.HaltReasonBaselineVerifyFailed): what
// the check saw at the commit it read .factory.yml from, and the directory
// its logs are kept in. Onboarding's setup agent is given it; a check that
// did not finish leaves none.
type failedBaselineRecord struct {
	Repository string              `json:"repository"`
	Commit     string              `json:"commit"`
	Verify     *run.BaselineVerify `json:"verify,omitempty"`
	FullSuite  *failedFullSuite    `json:"full_suite,omitempty"`
	CheckDir   string              `json:"check_dir"`
	CheckedAt  string              `json:"checked_at"`
}

// failedFullSuite is the full-suite command's run in a failed baseline check.
type failedFullSuite struct {
	ExitCode int    `json:"exit_code"`
	LogPath  string `json:"log_path"`
}

// newFailedBaselineRecord is the record of halted, a run of the check whose
// data dir is dataDir: the baseline file the verify step saved
// (run.LoadBaselineVerify, else the run record's copy) and the full-suite
// attempt. Repository, commit and time are the caller's.
func newFailedBaselineRecord(dataDir, checkDir string, halted *run.Run) *failedBaselineRecord {
	rec := &failedBaselineRecord{CheckDir: checkDir}
	if halted == nil {
		return rec
	}
	rec.Verify, _ = run.LoadBaselineVerify(run.Dir(dataDir, halted.ID))
	if rec.Verify == nil {
		rec.Verify = halted.BaselineVerify
	}
	if attempt, ok := baselineCheckAttempt(halted.Attempts, run.FullSuiteVerifyAttemptKind); ok {
		rec.FullSuite = &failedFullSuite{ExitCode: attempt.ExitCode, LogPath: attempt.LogPath}
	}
	return rec
}

// repairable reports whether the failure is the verify command's own, on the
// base commit itself: it ran to a failing exit, a setup command failed, or
// the commands left paths the repository does not ignore (which a changed
// command can avoid). A worker that could not start, a result inherited from
// another run and a verify command that passed and left nothing (a
// full-suite halt) are not.
func (r *failedBaselineRecord) repairable() bool {
	v := r.Verify
	return v != nil && (!v.Passed || v.LeftOutOfScopeCount > 0) && v.WorkerImageStale == "" && v.InheritedFrom == ""
}

// failedBaselineRecordPath is the failed record's file for the repository
// rooted at root.
func failedBaselineRecordPath(dataDir, root string) string {
	root = release.RepositoryRoot(root)
	return filepath.Join(dataDir, baselineChecksDir, baselineFailedDir, memory.StoreKey(filepath.Base(root), root)+".json")
}

// recordFailedBaseline writes rec as root's failed record, for commit (the
// one the check read .factory.yml from; the baseline's own base commit when
// empty), atomically, mode 0600.
func recordFailedBaseline(dataDir, root, commit string, rec *failedBaselineRecord, now time.Time) error {
	rec.Repository, rec.Commit, rec.CheckedAt = release.RepositoryRoot(root), commit, now.UTC().Format(time.RFC3339)
	if rec.Commit == "" && rec.Verify != nil {
		rec.Commit = rec.Verify.BaseSHA
	}
	path := failedBaselineRecordPath(dataDir, root)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(body, '\n'), 0o600)
}

// readFailedBaselineRecord reads root's failed record.
func readFailedBaselineRecord(dataDir, root string) (*failedBaselineRecord, error) {
	body, err := os.ReadFile(failedBaselineRecordPath(dataDir, root))
	if err != nil {
		return nil, err
	}
	var rec failedBaselineRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, fmt.Errorf("read failed baseline record: %w", err)
	}
	return &rec, nil
}

// baselineResults is what a passed baseline check leaves in its marker file
// (baselineCheckPassedMarker) for the record: each command's outcome and wall
// time as printed.
type baselineResults struct {
	Verify    string `json:"verify,omitempty"`
	FullSuite string `json:"full_suite,omitempty"`
	// PeakMemoryBytes is read from the check's data dir by the caller, never
	// from the marker file.
	PeakMemoryBytes uint64 `json:"-"`
}

// baselineCheckPeakMemory is the largest sandbox memory reading over every
// run under dataDir/runs; a run whose readings cannot be read counts none.
func baselineCheckPeakMemory(dataDir string) uint64 {
	var peak uint64
	dirs, _ := filepath.Glob(filepath.Join(dataDir, "runs", "*"))
	for _, d := range dirs {
		readings, _ := sandbox.RecordedWorkerMemory(dataDir, filepath.Base(d))
		for _, m := range readings {
			peak = max(peak, m.PeakBytes)
		}
	}
	return peak
}

// peakMemoryText is ", peak 1.5 GiB" for a reading, "" for none.
func peakMemoryText(peak uint64) string {
	if peak == 0 {
		return ""
	}
	return ", peak " + formatGiB(int64(peak))
}

// readBaselineResults reads the marker's results; an empty or unreadable
// marker has none.
func readBaselineResults(path string) baselineResults {
	var res baselineResults
	if body, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(body, &res)
	}
	return res
}

// baselineRecordPath is the record's file for the repository rooted at root.
func baselineRecordPath(dataDir, root string) string {
	root = release.RepositoryRoot(root)
	return filepath.Join(dataDir, baselineChecksDir, baselinePassedDir, memory.StoreKey(filepath.Base(root), root)+".json")
}

func readBaselineRecord(dataDir, root string) (*baselineRecord, error) {
	body, err := os.ReadFile(baselineRecordPath(dataDir, root))
	if err != nil {
		return nil, err
	}
	var rec baselineRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, fmt.Errorf("read baseline record: %w", err)
	}
	return &rec, nil
}

// writeBaselineRecord writes rec atomically, mode 0600.
func writeBaselineRecord(dataDir, root string, rec *baselineRecord) error {
	path := baselineRecordPath(dataDir, root)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(body, '\n'), 0o600)
}

// baselineRecordAt reads the blob ids of .factory.yml and AGENTS.md at commit
// ("" when absent) through the host boundary; an empty commit means HEAD's.
func baselineRecordAt(ctx context.Context, dp *deps, root, commit string) (*baselineRecord, error) {
	root = release.RepositoryRoot(root)
	if commit == "" {
		head, err := dp.host.headCommit(ctx, root)
		if err != nil {
			return nil, err
		}
		commit = head
	}
	rec := &baselineRecord{Repository: root, Commit: commit}
	for path, dst := range map[string]*string{".factory.yml": &rec.FactoryYMLBlob, "AGENTS.md": &rec.AgentsBlob} {
		body, found, err := dp.host.blobAtCommit(ctx, root, commit, path)
		if err != nil {
			return nil, fmt.Errorf("read %s at %s: %w", path, commit, err)
		}
		if found {
			*dst = gitBlobID(body)
		}
	}
	return rec, nil
}

// gitBlobID is the object id git gives a blob with this content.
func gitBlobID(content []byte) string {
	h := sha1.New() //nolint:gosec // see the import
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// recordPassedBaseline records that the baseline check passed at commit, the
// one the check read .factory.yml from (HEAD when empty: no committed
// .factory.yml was read), not whatever HEAD is when it ends.
func recordPassedBaseline(dp *deps, dataDir, root, commit, verifyCommand, fullSuiteCommand string, results baselineResults, now time.Time) error {
	rec, err := baselineRecordAt(context.Background(), dp, root, commit)
	if err != nil {
		return err
	}
	rec.VerifyCommand, rec.FullSuiteCommand, rec.CheckedAt = verifyCommand, fullSuiteCommand, now.UTC().Format(time.RFC3339)
	rec.VerifyResult, rec.FullSuiteResult = results.Verify, results.FullSuite
	rec.PeakMemoryBytes = results.PeakMemoryBytes
	return writeBaselineRecord(dataDir, root, rec)
}

// baselineRecordCurrent reports whether a passed baseline check is on record
// for root and HEAD still has its .factory.yml and AGENTS.md blobs. A missing
// or unreadable record, or a git failure, is false: run the check.
func baselineRecordCurrent(dp *deps, dataDir, root string) bool {
	rec, err := readBaselineRecord(dataDir, root)
	if err != nil {
		return false
	}
	now, err := baselineRecordAt(context.Background(), dp, root, "")
	return err == nil && rec.FactoryYMLBlob == now.FactoryYMLBlob && rec.AgentsBlob == now.AgentsBlob
}
