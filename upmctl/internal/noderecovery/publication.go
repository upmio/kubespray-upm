package noderecovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	ErrPublicationInvalid = errors.New("node recovery publication is invalid")
	ErrPublicationDrift   = errors.New("node recovery publication local state drift")
)

var (
	publicationIDPattern = regexp.MustCompile(`^recovery-publication-[a-f0-9]{64}$`)
	digestPattern        = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	lockIDPattern        = regexp.MustCompile(`^lock-[a-f0-9]{64}$`)
)

var publicationArtifactContracts = []struct {
	kind  string
	paths []string
}{
	{kind: "inventory", paths: []string{"inventory/sample/vagrant_ansible_inventory", ".vagrant/provisioners/ansible/inventory/vagrant_ansible_inventory"}},
	{kind: "legacy-config", paths: []string{"vagrant/config.rb"}},
	{kind: "typed-config", paths: []string{".upmctl/environment-config.json"}},
	{kind: "managed-state", paths: []string{".upmctl/state.json"}},
}

// publicationCrashCheckpoint is an inert production hook. The explicitly
// tagged upmctl_test candidate replaces it with an environment-bound,
// audit-logged process crash so real recovery tests can stop at deterministic
// durable publication boundaries. Release builds cannot activate it.
var publicationCrashCheckpoint = func(string, string) {}

// ArtifactTransition is an internal publication instruction. Callers must
// provide the already-rendered exact before and after bytes; PublicationStore
// owns durable staging, compare-and-swap replacement and roll-forward.
type ArtifactTransition struct {
	Kind   string
	Path   string
	Mode   fs.FileMode
	Before []byte
	After  []byte
}

type Publication struct {
	TransactionID string
	OperationID   string
	EnvironmentID string
	Target        string
	// LockID and FencingToken are the immutable fence of the Operation that
	// prepared this publication.  They are intentionally stored in the
	// manifest: a later local-only continuation must prove that it belongs to
	// that exact claimed Operation before it can advance the publication.
	LockID       string
	FencingToken uint64
	Artifacts    []ArtifactTransition
}

// Fencing identifies one Environment-lock generation.  It is kept local to
// the publication package so this low-level compare-and-swap store does not
// depend on the operation package.
type Fencing struct {
	LockID string
	Token  uint64
}

type PublicationOutcome struct {
	TransactionID  string
	ManifestDigest string
	Published      int
	Committed      bool
	// OriginalFencing is immutable manifest evidence. EffectiveFencing is the
	// highest durable fencing token accepted for this publication.
	OriginalFencing  Fencing
	EffectiveFencing Fencing
}

// PublicationState is the exact durable state of a node.remove publication.
// PREPARED is deliberately distinct from ACTIVE: it permits a crash after the
// manifest was durably written but before active.json was created only when
// every canonical artifact still has its before image.
type PublicationState string

const (
	PublicationPrepared        PublicationState = "PREPARED"
	PublicationActive          PublicationState = "ACTIVE"
	PublicationCommitted       PublicationState = "COMMITTED"
	PublicationCommittedActive PublicationState = "COMMITTED_ACTIVE"
)

type PublicationStatus struct {
	State   PublicationState
	Outcome PublicationOutcome
	// AllBefore is true only when all four canonical artifacts still match the
	// immutable before images. PREPARED always has this value; ACTIVE can also
	// have it after active.json is durable but before the first replacement.
	// Callers use it to distinguish a valid pre-publication Managed Environment
	// from a mixed ACTIVE vector whose Context must be invalid.
	AllBefore bool
	// AllAfter is a read-only classification of the canonical four-file
	// vector. It is true for COMMITTED states and for the tiny crash window
	// after state.json has been replaced but before the committed marker is
	// created. Callers use it to distinguish that exact valid-context window
	// from a mixed ACTIVE publication; it does not authorize any write itself.
	AllAfter bool
}

type PublicationStore struct {
	workspace    string
	afterPublish func(kind string) error
}

func NewPublicationStore(workspace string) *PublicationStore {
	return &PublicationStore{workspace: filepath.Clean(workspace)}
}

// Active proves that an exact, uncommitted publication is the active local
// topology transition. It is deliberately read-only: callers use it before
// acquiring an environment lock to decide whether a narrow recovery path is
// even eligible. A missing, completed, or unrelated publication is not an
// active transition.
func (s *PublicationStore) Active(transactionID, operationID, environmentID, target string) (bool, error) {
	manifestPath := filepath.Join(s.transactionDirectory(transactionID), "manifest.json")
	if _, err := os.Lstat(manifestPath); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return true, fmt.Errorf("%w: inspect manifest: %v", ErrPublicationInvalid, err)
	}
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return true, err
	}
	if operationID == "" || environmentID == "" || target == "" || manifest.OperationID != operationID || manifest.EnvironmentID != environmentID || manifest.Target != target {
		return true, fmt.Errorf("%w: active publication identity does not match", ErrPublicationInvalid)
	}
	activeRaw, err := secureReadRegular(s.activePath(), 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("%w: inspect active marker: %v", ErrPublicationInvalid, err)
	}
	var active activePublication
	if err := decodeStrictJSON(activeRaw, &active); err != nil || active.TransactionID != transactionID || active.ManifestDigest != manifest.Digest {
		return true, fmt.Errorf("%w: active marker does not bind the manifest", ErrPublicationInvalid)
	}
	committed, err := s.committed(manifest)
	if err != nil {
		return true, err
	}
	if committed {
		return true, fmt.Errorf("%w: a committed publication must not retain an active marker", ErrPublicationInvalid)
	}
	storedFencing, err := s.loadFencingToken(transactionID)
	if err != nil || storedFencing < manifest.FencingToken {
		return true, fmt.Errorf("%w: active publication fencing token is invalid", ErrPublicationInvalid)
	}
	return true, nil
}

// Committed proves that an exact publication has durably reached its complete
// after-image. It never creates, removes, or rewrites an artifact; callers
// use it to continue only the journal suffix after a process crashed after
// state.json was published.
func (s *PublicationStore) Committed(transactionID, operationID, environmentID, target string) (PublicationOutcome, bool, error) {
	manifestPath := filepath.Join(s.transactionDirectory(transactionID), "manifest.json")
	if _, err := os.Lstat(manifestPath); errors.Is(err, os.ErrNotExist) {
		return PublicationOutcome{}, false, nil
	} else if err != nil {
		return PublicationOutcome{}, true, fmt.Errorf("%w: inspect manifest: %v", ErrPublicationInvalid, err)
	}
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return PublicationOutcome{}, true, err
	}
	if operationID == "" || environmentID == "" || target == "" || manifest.OperationID != operationID || manifest.EnvironmentID != environmentID || manifest.Target != target {
		return PublicationOutcome{}, true, fmt.Errorf("%w: committed publication identity does not match", ErrPublicationInvalid)
	}
	committed, err := s.committed(manifest)
	if err != nil {
		return PublicationOutcome{}, true, err
	}
	if !committed {
		return PublicationOutcome{}, false, nil
	}
	for _, item := range manifest.Artifacts {
		path, pathErr := s.canonicalPath(item.RelativePath)
		if pathErr != nil {
			return PublicationOutcome{}, true, pathErr
		}
		contents, readErr := secureReadRegular(path, fs.FileMode(item.Mode))
		if readErr != nil || digestBytes(contents) != item.AfterDigest {
			return PublicationOutcome{}, true, fmt.Errorf("%w: committed %s artifact is not at its after image", ErrPublicationInvalid, item.Kind)
		}
	}
	outcome, outcomeErr := s.outcome(manifest, true)
	if outcomeErr != nil {
		return PublicationOutcome{}, true, outcomeErr
	}
	return outcome, true, nil
}

// InspectNodeRemove is a read-only authorization probe for the sole
// in-place continuation allowed by the application service.  The caller must
// supply the immutable Operation/Claim fence; that makes a manifest from a
// different operation or fencing generation fail closed before a new lock is
// issued.  It distinguishes PREPARED from ACTIVE instead of silently
// recreating active.json for an arbitrary incomplete transaction.
func (s *PublicationStore) InspectNodeRemove(transactionID, operationID, environmentID, target string, original Fencing) (PublicationStatus, bool, error) {
	manifestPath := filepath.Join(s.transactionDirectory(transactionID), "manifest.json")
	if _, err := os.Lstat(manifestPath); errors.Is(err, os.ErrNotExist) {
		return PublicationStatus{}, false, nil
	} else if err != nil {
		return PublicationStatus{}, true, fmt.Errorf("%w: inspect manifest: %v", ErrPublicationInvalid, err)
	}
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return PublicationStatus{}, true, err
	}
	if err := exactNodeRemovePublicationBinding(manifest, transactionID, operationID, environmentID, target, original); err != nil {
		return PublicationStatus{}, true, err
	}
	outcome, err := s.outcome(manifest, false)
	if err != nil {
		return PublicationStatus{}, true, err
	}
	committed, err := s.committed(manifest)
	if err != nil {
		return PublicationStatus{}, true, err
	}
	active, activeFound, activeErr := s.exactActive(manifest)
	if activeErr != nil {
		return PublicationStatus{}, true, activeErr
	}
	_ = active

	states, err := s.artifactStates(manifest)
	if err != nil {
		return PublicationStatus{}, true, err
	}
	if committed {
		if !allArtifactStates(states, true) {
			return PublicationStatus{}, true, fmt.Errorf("%w: committed publication is not at its complete after image", ErrPublicationInvalid)
		}
		if err := s.validateStagedBlobs(manifest); err != nil {
			return PublicationStatus{}, true, err
		}
		outcome.Committed = true
		if activeFound {
			return PublicationStatus{State: PublicationCommittedActive, Outcome: outcome, AllAfter: true}, true, nil
		}
		return PublicationStatus{State: PublicationCommitted, Outcome: outcome, AllAfter: true}, true, nil
	}
	if activeFound {
		if err := s.validateStagedBlobs(manifest); err != nil {
			return PublicationStatus{}, true, err
		}
		return PublicationStatus{
			State:     PublicationActive,
			Outcome:   outcome,
			AllBefore: allArtifactStates(states, false),
			AllAfter:  allArtifactStates(states, true),
		}, true, nil
	}
	if !allArtifactStates(states, false) {
		return PublicationStatus{}, true, fmt.Errorf("%w: publication without active marker is not an all-before prepared transition", ErrPublicationInvalid)
	}
	if err := s.validateStagedBlobs(manifest); err != nil {
		return PublicationStatus{}, true, err
	}
	return PublicationStatus{State: PublicationPrepared, Outcome: outcome, AllBefore: true}, true, nil
}

// ResumeNodeRemove advances only an exact, active/prepared ordinary
// node.remove publication under a strictly newer lease.  It is not a generic
// operation-resume API: it never touches a journal or invokes an executor.
// A committed publication is returned as-is (or has only its matching stale
// active marker removed), because its four canonical artifacts are already
// authoritative.
func (s *PublicationStore) ResumeNodeRemove(transactionID, operationID, environmentID, target string, original, continuation Fencing) (PublicationOutcome, bool, error) {
	status, found, err := s.InspectNodeRemove(transactionID, operationID, environmentID, target, original)
	if err != nil || !found {
		return PublicationOutcome{}, found, err
	}
	switch status.State {
	case PublicationCommitted:
		// A journal suffix that has not yet recorded the publication must bind
		// the newly acquired lease before it can use this committed vector as
		// evidence.  The caller deliberately skips this method once that POST
		// observation exists, so a later Apply never advances the fence merely
		// to re-read a completed publication.
		if err := strictContinuationFencing(original, status.Outcome.EffectiveFencing, continuation); err != nil {
			return PublicationOutcome{}, true, err
		}
		if err := s.advanceFencingTokenStrict(transactionID, continuation.Token); err != nil {
			return PublicationOutcome{}, true, err
		}
		outcome, outcomeErr := s.committedOutcomeForTransaction(transactionID)
		return outcome, true, outcomeErr
	case PublicationCommittedActive:
		if err := strictContinuationFencing(original, status.Outcome.EffectiveFencing, continuation); err != nil {
			return PublicationOutcome{}, true, err
		}
		if err := s.advanceFencingTokenStrict(transactionID, continuation.Token); err != nil {
			return PublicationOutcome{}, true, err
		}
		outcome, reconcileErr := s.Reconcile(transactionID)
		return outcome, true, reconcileErr
	case PublicationPrepared, PublicationActive:
		if err := strictContinuationFencing(original, status.Outcome.EffectiveFencing, continuation); err != nil {
			return PublicationOutcome{}, true, err
		}
		if status.State == PublicationPrepared {
			if err := s.activatePrepared(transactionID); err != nil {
				return PublicationOutcome{}, true, err
			}
		}
	default:
		return PublicationOutcome{}, true, fmt.Errorf("%w: unknown publication state", ErrPublicationInvalid)
	}
	if err := s.advanceFencingTokenStrict(transactionID, continuation.Token); err != nil {
		return PublicationOutcome{}, true, err
	}
	outcome, reconcileErr := s.Reconcile(transactionID)
	if reconcileErr != nil {
		return PublicationOutcome{}, true, reconcileErr
	}
	outcome.EffectiveFencing = continuation
	return outcome, true, nil
}

// ReconcileInitialNodeRemove is the initial, same-lease half of the ordinary
// node.remove publication protocol.  It is intentionally separate from
// ResumeNodeRemove: the original operation fence is allowed exactly here, but
// never in a later continuation.  It is useful after a process error inside
// the original Apply invocation, before control returns and a new Environment
// lease is acquired.
func (s *PublicationStore) ReconcileInitialNodeRemove(transactionID, operationID, environmentID, target string, original Fencing) (PublicationOutcome, bool, error) {
	status, found, err := s.InspectNodeRemove(transactionID, operationID, environmentID, target, original)
	if err != nil || !found {
		return PublicationOutcome{}, found, err
	}
	if status.Outcome.EffectiveFencing != original {
		return PublicationOutcome{}, true, fmt.Errorf("%w: initial publication cannot reuse an advanced continuation fence", ErrPublicationInvalid)
	}
	switch status.State {
	case PublicationCommitted:
		return status.Outcome, true, nil
	case PublicationCommittedActive:
		outcome, reconcileErr := s.Reconcile(transactionID)
		return outcome, true, reconcileErr
	case PublicationPrepared:
		if err := s.activatePrepared(transactionID); err != nil {
			return PublicationOutcome{}, true, err
		}
	}
	outcome, reconcileErr := s.Reconcile(transactionID)
	return outcome, true, reconcileErr
}

// PrepareAndReconcileInitialNodeRemove creates the immutable publication
// vector only when no transaction exists.  If an exact transaction already
// exists it only continues it with the original fence; a manifest with a
// mismatched identity/fence is a hard error and is never overwritten.
func (s *PublicationStore) PrepareAndReconcileInitialNodeRemove(value Publication) (PublicationOutcome, error) {
	original := Fencing{LockID: value.LockID, Token: value.FencingToken}
	if _, found, err := s.InspectNodeRemove(value.TransactionID, value.OperationID, value.EnvironmentID, value.Target, original); found || err != nil {
		if err != nil {
			return PublicationOutcome{}, err
		}
		outcome, _, reconcileErr := s.ReconcileInitialNodeRemove(value.TransactionID, value.OperationID, value.EnvironmentID, value.Target, original)
		return outcome, reconcileErr
	}
	if _, err := s.Prepare(value); err != nil {
		return PublicationOutcome{}, err
	}
	outcome, _, err := s.ReconcileInitialNodeRemove(value.TransactionID, value.OperationID, value.EnvironmentID, value.Target, original)
	return outcome, err
}

// Resume continues an already prepared publication under a newer fencing
// token. The immutable root Operation, environment and target must match; the
// token may only advance. It returns found=false when no manifest exists.
func (s *PublicationStore) Resume(transactionID, operationID, environmentID, target string, fencingToken uint64) (PublicationOutcome, bool, error) {
	manifestPath := filepath.Join(s.transactionDirectory(transactionID), "manifest.json")
	if _, err := os.Lstat(manifestPath); errors.Is(err, os.ErrNotExist) {
		return PublicationOutcome{}, false, nil
	} else if err != nil {
		return PublicationOutcome{}, true, fmt.Errorf("%w: inspect manifest: %v", ErrPublicationInvalid, err)
	}
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return PublicationOutcome{}, true, err
	}
	if operationID == "" || environmentID == "" || target == "" || fencingToken == 0 || manifest.OperationID != operationID || manifest.EnvironmentID != environmentID || manifest.Target != target {
		return PublicationOutcome{}, true, fmt.Errorf("%w: resume identity or fencing does not match", ErrPublicationInvalid)
	}
	if err := s.advanceFencingToken(transactionID, fencingToken); err != nil {
		return PublicationOutcome{}, true, err
	}
	if _, err := os.Lstat(s.activePath()); errors.Is(err, os.ErrNotExist) {
		committed, committedErr := s.committed(manifest)
		if committedErr != nil {
			return PublicationOutcome{}, true, committedErr
		}
		if !committed {
			activeBytes, marshalErr := json.Marshal(activePublication{TransactionID: manifest.TransactionID, ManifestDigest: manifest.Digest})
			if marshalErr != nil {
				return PublicationOutcome{}, true, marshalErr
			}
			if err := writeCreateOnly(s.activePath(), append(activeBytes, '\n'), 0o600); err != nil {
				return PublicationOutcome{}, true, fmt.Errorf("restore active marker: %w", err)
			}
		}
	} else if err != nil {
		return PublicationOutcome{}, true, fmt.Errorf("%w: inspect active marker: %v", ErrPublicationInvalid, err)
	}
	outcome, err := s.Reconcile(transactionID)
	return outcome, true, err
}

func (s *PublicationStore) Prepared(transactionID, operationID, environmentID, target string) (bool, error) {
	manifestPath := filepath.Join(s.transactionDirectory(transactionID), "manifest.json")
	if _, err := os.Lstat(manifestPath); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return true, fmt.Errorf("%w: inspect manifest: %v", ErrPublicationInvalid, err)
	}
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return true, err
	}
	if manifest.OperationID != operationID || manifest.EnvironmentID != environmentID || manifest.Target != target {
		return true, fmt.Errorf("%w: prepared publication identity does not match", ErrPublicationInvalid)
	}
	return true, nil
}

type publicationManifest struct {
	SchemaVersion int                       `json:"schemaVersion"`
	TransactionID string                    `json:"transactionId"`
	OperationID   string                    `json:"operationId"`
	EnvironmentID string                    `json:"environmentId"`
	Target        string                    `json:"target"`
	LockID        string                    `json:"lockId"`
	FencingToken  uint64                    `json:"fencingToken"`
	Artifacts     []publicationManifestItem `json:"artifacts"`
	Digest        string                    `json:"manifestDigest"`
}

type publicationManifestItem struct {
	Kind         string `json:"kind"`
	RelativePath string `json:"relativePath"`
	Mode         uint32 `json:"mode"`
	BeforeDigest string `json:"beforeDigest"`
	AfterDigest  string `json:"afterDigest"`
	Blob         string `json:"blob"`
}

type activePublication struct {
	TransactionID  string `json:"transactionId"`
	ManifestDigest string `json:"manifestDigest"`
}

func (s *PublicationStore) Prepare(value Publication) (PublicationOutcome, error) {
	manifest, staged, err := s.buildManifest(value)
	if err != nil {
		return PublicationOutcome{}, err
	}
	for index, item := range manifest.Artifacts {
		path, err := s.canonicalPath(item.RelativePath)
		if err != nil {
			return PublicationOutcome{}, err
		}
		current, err := secureReadRegular(path, fs.FileMode(item.Mode))
		if err != nil {
			return PublicationOutcome{}, fmt.Errorf("%w: inspect %s: %v", ErrPublicationInvalid, item.Kind, err)
		}
		if digestBytes(current) != item.BeforeDigest {
			return PublicationOutcome{}, fmt.Errorf("%w: %s is not at the admitted before digest", ErrPublicationDrift, item.Kind)
		}
		if !bytes.Equal(current, value.Artifacts[index].Before) {
			return PublicationOutcome{}, fmt.Errorf("%w: %s before bytes do not match", ErrPublicationDrift, item.Kind)
		}
	}

	directory := s.transactionDirectory(value.TransactionID)
	if err := os.MkdirAll(filepath.Join(directory, "blobs"), 0o700); err != nil {
		return PublicationOutcome{}, err
	}
	if err := syncDirectory(filepath.Dir(directory)); err != nil {
		return PublicationOutcome{}, err
	}
	for index, item := range manifest.Artifacts {
		if err := writeCreateOnly(filepath.Join(directory, item.Blob), staged[index], 0o600); err != nil {
			return PublicationOutcome{}, fmt.Errorf("stage %s: %w", item.Kind, err)
		}
	}
	if err := writeCreateOnly(s.fencingPath(value.TransactionID), fencingTokenBytes(value.FencingToken), 0o600); err != nil {
		return PublicationOutcome{}, fmt.Errorf("publish fencing token: %w", err)
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return PublicationOutcome{}, err
	}
	manifestBytes = append(manifestBytes, '\n')
	if err := writeCreateOnly(filepath.Join(directory, "manifest.json"), manifestBytes, 0o600); err != nil {
		return PublicationOutcome{}, fmt.Errorf("publish manifest: %w", err)
	}
	publicationCrashCheckpoint("PREPARED", manifest.EnvironmentID)
	activeBytes, err := json.Marshal(activePublication{TransactionID: manifest.TransactionID, ManifestDigest: manifest.Digest})
	if err != nil {
		return PublicationOutcome{}, err
	}
	activeBytes = append(activeBytes, '\n')
	if err := writeCreateOnly(s.activePath(), activeBytes, 0o600); err != nil {
		return PublicationOutcome{}, fmt.Errorf("publish active marker: %w", err)
	}
	return PublicationOutcome{TransactionID: value.TransactionID, ManifestDigest: manifest.Digest, OriginalFencing: Fencing{LockID: manifest.LockID, Token: manifest.FencingToken}, EffectiveFencing: Fencing{LockID: manifest.LockID, Token: manifest.FencingToken}}, nil
}

func (s *PublicationStore) Reconcile(transactionID string) (PublicationOutcome, error) {
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return PublicationOutcome{}, err
	}
	committed, committedErr := s.committed(manifest)
	if committedErr != nil {
		return PublicationOutcome{}, committedErr
	}
	if committed {
		activeRaw, activeErr := secureReadRegular(s.activePath(), 0o600)
		if errors.Is(activeErr, os.ErrNotExist) {
			return s.committedOutcome(manifest)
		}
		var active activePublication
		if activeErr != nil || decodeStrictJSON(activeRaw, &active) != nil || active.TransactionID != transactionID || active.ManifestDigest != manifest.Digest {
			return PublicationOutcome{}, fmt.Errorf("%w: committed publication active marker is invalid", ErrPublicationInvalid)
		}
		if err := os.Remove(s.activePath()); err != nil {
			return PublicationOutcome{}, fmt.Errorf("clear committed active publication: %w", err)
		}
		if err := syncDirectory(filepath.Dir(s.activePath())); err != nil {
			return PublicationOutcome{}, err
		}
		return s.committedOutcome(manifest)
	}
	activeRaw, err := secureReadRegular(s.activePath(), 0o600)
	if err != nil {
		return PublicationOutcome{}, fmt.Errorf("%w: active marker: %v", ErrPublicationInvalid, err)
	}
	var active activePublication
	if err := decodeStrictJSON(activeRaw, &active); err != nil || active.TransactionID != transactionID || active.ManifestDigest != manifest.Digest {
		return PublicationOutcome{}, fmt.Errorf("%w: active marker does not bind the manifest", ErrPublicationInvalid)
	}

	// Classify every artifact before the first write. This prevents a third
	// digest late in the vector from causing an earlier file to be published.
	states := make([]bool, len(manifest.Artifacts))
	for index, item := range manifest.Artifacts {
		path, err := s.canonicalPath(item.RelativePath)
		if err != nil {
			return PublicationOutcome{}, err
		}
		current, err := secureReadRegular(path, fs.FileMode(item.Mode))
		if err != nil {
			return PublicationOutcome{}, fmt.Errorf("%w: inspect %s: %v", ErrPublicationInvalid, item.Kind, err)
		}
		switch digestBytes(current) {
		case item.AfterDigest:
			states[index] = true
		case item.BeforeDigest:
			states[index] = false
		default:
			return PublicationOutcome{}, fmt.Errorf("%w: %s is neither before nor after", ErrPublicationDrift, item.Kind)
		}
	}

	for index, item := range manifest.Artifacts {
		if states[index] {
			continue
		}
		blob, err := secureReadRegular(filepath.Join(s.transactionDirectory(transactionID), item.Blob), 0o600)
		if err != nil || digestBytes(blob) != item.AfterDigest {
			return PublicationOutcome{}, fmt.Errorf("%w: staged %s blob is invalid", ErrPublicationInvalid, item.Kind)
		}
		path, _ := s.canonicalPath(item.RelativePath)
		if err := atomicCompareAndReplace(path, item.BeforeDigest, blob, fs.FileMode(item.Mode)); err != nil {
			return PublicationOutcome{}, err
		}
		if s.afterPublish != nil {
			if err := s.afterPublish(item.Kind); err != nil {
				return PublicationOutcome{}, err
			}
		}
		if index == 0 {
			publicationCrashCheckpoint("ACTIVE_MIXED", manifest.EnvironmentID)
		}
	}
	publicationCrashCheckpoint("ACTIVE_ALL_AFTER", manifest.EnvironmentID)

	if err := writeCreateOnly(filepath.Join(s.transactionDirectory(transactionID), "committed"), []byte(manifest.Digest+"\n"), 0o600); err != nil {
		return PublicationOutcome{}, fmt.Errorf("commit publication: %w", err)
	}
	publicationCrashCheckpoint("COMMITTED_ACTIVE", manifest.EnvironmentID)
	if err := os.Remove(s.activePath()); err != nil {
		return PublicationOutcome{}, fmt.Errorf("clear active publication: %w", err)
	}
	if err := syncDirectory(filepath.Dir(s.activePath())); err != nil {
		return PublicationOutcome{}, err
	}
	publicationCrashCheckpoint("COMMITTED", manifest.EnvironmentID)
	return s.committedOutcome(manifest)
}

func (s *PublicationStore) buildManifest(value Publication) (publicationManifest, [][]byte, error) {
	if s.workspace == "." || !publicationIDPattern.MatchString(value.TransactionID) || value.OperationID == "" || value.EnvironmentID == "" || value.Target == "" || !lockIDPattern.MatchString(value.LockID) || value.FencingToken == 0 {
		return publicationManifest{}, nil, fmt.Errorf("%w: identity binding is incomplete", ErrPublicationInvalid)
	}
	if len(value.Artifacts) != len(publicationArtifactContracts) {
		return publicationManifest{}, nil, fmt.Errorf("%w: exactly four artifacts are required", ErrPublicationInvalid)
	}
	manifest := publicationManifest{SchemaVersion: 2, TransactionID: value.TransactionID, OperationID: value.OperationID, EnvironmentID: value.EnvironmentID, Target: value.Target, LockID: value.LockID, FencingToken: value.FencingToken}
	staged := make([][]byte, 0, len(value.Artifacts))
	seen := map[string]struct{}{}
	for index, artifact := range value.Artifacts {
		mode := artifact.Mode.Perm()
		contract := publicationArtifactContracts[index]
		if artifact.Kind != contract.kind || len(artifact.Before) == 0 || len(artifact.After) == 0 || !validPublicationMode(artifact.Kind, mode) {
			return publicationManifest{}, nil, fmt.Errorf("%w: artifact %d contract is invalid", ErrPublicationInvalid, index)
		}
		absolute, err := filepath.Abs(artifact.Path)
		if err != nil {
			return publicationManifest{}, nil, err
		}
		relative, err := filepath.Rel(s.workspace, absolute)
		if err != nil || relative == "." || relative == ".." || filepath.IsAbs(relative) || len(relative) >= 3 && relative[:3] == ".."+string(filepath.Separator) {
			return publicationManifest{}, nil, fmt.Errorf("%w: artifact path escapes workspace", ErrPublicationInvalid)
		}
		if _, duplicate := seen[relative]; duplicate {
			return publicationManifest{}, nil, fmt.Errorf("%w: duplicate artifact path", ErrPublicationInvalid)
		}
		relative = filepath.ToSlash(relative)
		if !oneOf(relative, contract.paths) {
			return publicationManifest{}, nil, fmt.Errorf("%w: artifact %d path is not allowlisted", ErrPublicationInvalid, index)
		}
		seen[relative] = struct{}{}
		blob := filepath.Join("blobs", fmt.Sprintf("%02d-%s", index+1, artifact.Kind))
		manifest.Artifacts = append(manifest.Artifacts, publicationManifestItem{Kind: artifact.Kind, RelativePath: relative, Mode: uint32(mode), BeforeDigest: digestBytes(artifact.Before), AfterDigest: digestBytes(artifact.After), Blob: filepath.ToSlash(blob)})
		staged = append(staged, append([]byte(nil), artifact.After...))
	}
	manifest.Digest = digestManifest(manifest)
	return manifest, staged, nil
}

func (s *PublicationStore) loadManifest(transactionID string) (publicationManifest, error) {
	if !publicationIDPattern.MatchString(transactionID) {
		return publicationManifest{}, fmt.Errorf("%w: transaction ID", ErrPublicationInvalid)
	}
	raw, err := secureReadRegular(filepath.Join(s.transactionDirectory(transactionID), "manifest.json"), 0o600)
	if err != nil {
		return publicationManifest{}, fmt.Errorf("%w: read manifest: %v", ErrPublicationInvalid, err)
	}
	var manifest publicationManifest
	if err := decodeStrictJSON(raw, &manifest); err != nil || manifest.TransactionID != transactionID || manifest.SchemaVersion != 2 || manifest.Digest == "" || digestManifest(manifest) != manifest.Digest {
		return publicationManifest{}, fmt.Errorf("%w: manifest integrity", ErrPublicationInvalid)
	}
	if err := s.validateManifest(manifest); err != nil {
		return publicationManifest{}, err
	}
	currentToken, err := s.loadFencingToken(transactionID)
	if err != nil || currentToken < manifest.FencingToken {
		return publicationManifest{}, fmt.Errorf("%w: durable fencing token is invalid", ErrPublicationInvalid)
	}
	return manifest, nil
}

func (s *PublicationStore) validateManifest(manifest publicationManifest) error {
	if manifest.OperationID == "" || manifest.EnvironmentID == "" || manifest.Target == "" || !lockIDPattern.MatchString(manifest.LockID) || manifest.FencingToken == 0 || !digestPattern.MatchString(manifest.Digest) {
		return fmt.Errorf("%w: manifest identity contract", ErrPublicationInvalid)
	}
	if len(manifest.Artifacts) != len(publicationArtifactContracts) {
		return fmt.Errorf("%w: manifest must contain exactly four artifacts", ErrPublicationInvalid)
	}
	seen := make(map[string]struct{}, len(manifest.Artifacts))
	for index, item := range manifest.Artifacts {
		contract := publicationArtifactContracts[index]
		expectedBlob := fmt.Sprintf("blobs/%02d-%s", index+1, contract.kind)
		canonicalRelative := filepath.ToSlash(filepath.Clean(filepath.FromSlash(item.RelativePath)))
		if item.Kind != contract.kind || item.RelativePath != canonicalRelative || !oneOf(item.RelativePath, contract.paths) || item.Blob != expectedBlob || !validPublicationMode(item.Kind, fs.FileMode(item.Mode)) || !digestPattern.MatchString(item.BeforeDigest) || !digestPattern.MatchString(item.AfterDigest) {
			return fmt.Errorf("%w: manifest artifact %d contract", ErrPublicationInvalid, index)
		}
		if _, duplicate := seen[item.RelativePath]; duplicate {
			return fmt.Errorf("%w: manifest artifact paths are duplicated", ErrPublicationInvalid)
		}
		seen[item.RelativePath] = struct{}{}
		if _, err := s.canonicalPath(item.RelativePath); err != nil {
			return err
		}
	}
	return nil
}

func exactNodeRemovePublicationBinding(manifest publicationManifest, transactionID, operationID, environmentID, target string, original Fencing) error {
	if operationID == "" || environmentID == "" || target == "" || !lockIDPattern.MatchString(original.LockID) || original.Token == 0 || manifest.TransactionID != transactionID || manifest.OperationID != operationID || manifest.EnvironmentID != environmentID || manifest.Target != target || manifest.LockID != original.LockID || manifest.FencingToken != original.Token {
		return fmt.Errorf("%w: node.remove publication identity or original fencing does not match", ErrPublicationInvalid)
	}
	return nil
}

func (s *PublicationStore) outcome(manifest publicationManifest, committed bool) (PublicationOutcome, error) {
	current, err := s.loadFencingToken(manifest.TransactionID)
	if err != nil || current < manifest.FencingToken {
		return PublicationOutcome{}, fmt.Errorf("%w: durable fencing token is invalid", ErrPublicationInvalid)
	}
	return PublicationOutcome{
		TransactionID: manifest.TransactionID, ManifestDigest: manifest.Digest,
		Published: len(manifest.Artifacts), Committed: committed,
		OriginalFencing:  Fencing{LockID: manifest.LockID, Token: manifest.FencingToken},
		EffectiveFencing: Fencing{LockID: manifest.LockID, Token: current},
	}, nil
}

func (s *PublicationStore) committedOutcome(manifest publicationManifest) (PublicationOutcome, error) {
	return s.outcome(manifest, true)
}

func (s *PublicationStore) exactActive(manifest publicationManifest) (activePublication, bool, error) {
	raw, err := secureReadRegular(s.activePath(), 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return activePublication{}, false, nil
	}
	if err != nil {
		return activePublication{}, false, fmt.Errorf("%w: inspect active marker: %v", ErrPublicationInvalid, err)
	}
	var active activePublication
	if err := decodeStrictJSON(raw, &active); err != nil || active.TransactionID != manifest.TransactionID || active.ManifestDigest != manifest.Digest {
		return activePublication{}, false, fmt.Errorf("%w: active marker does not bind the manifest", ErrPublicationInvalid)
	}
	return active, true, nil
}

func strictContinuationFencing(original, effective, continuation Fencing) error {
	if continuation.LockID != original.LockID || continuation.Token <= original.Token || continuation.Token <= effective.Token {
		return fmt.Errorf("%w: continuation fencing must retain the original lock ID and strictly advance its token", ErrPublicationInvalid)
	}
	return nil
}

// activatePrepared is used only after InspectNodeRemove has proven the exact
// manifest identity, original fencing, staged blobs, and all-before artifact
// vector.  Keeping this tiny write isolated makes the PREPARED crash boundary
// explicit rather than allowing Resume to recreate arbitrary missing markers.
func (s *PublicationStore) activatePrepared(transactionID string) error {
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return err
	}
	activeBytes, err := json.Marshal(activePublication{TransactionID: manifest.TransactionID, ManifestDigest: manifest.Digest})
	if err != nil {
		return err
	}
	if err := writeCreateOnly(s.activePath(), append(activeBytes, '\n'), 0o600); err != nil {
		return fmt.Errorf("activate prepared publication: %w", err)
	}
	return nil
}

func (s *PublicationStore) committedOutcomeForTransaction(transactionID string) (PublicationOutcome, error) {
	manifest, err := s.loadManifest(transactionID)
	if err != nil {
		return PublicationOutcome{}, err
	}
	committed, err := s.committed(manifest)
	if err != nil || !committed {
		if err == nil {
			err = fmt.Errorf("%w: expected committed publication", ErrPublicationInvalid)
		}
		return PublicationOutcome{}, err
	}
	return s.committedOutcome(manifest)
}

// artifactStates returns true for after-image and false for before-image. It
// rejects a third image before any local roll-forward can write a file.
func (s *PublicationStore) artifactStates(manifest publicationManifest) ([]bool, error) {
	states := make([]bool, len(manifest.Artifacts))
	for index, item := range manifest.Artifacts {
		path, err := s.canonicalPath(item.RelativePath)
		if err != nil {
			return nil, err
		}
		current, err := secureReadRegular(path, fs.FileMode(item.Mode))
		if err != nil {
			return nil, fmt.Errorf("%w: inspect %s: %v", ErrPublicationInvalid, item.Kind, err)
		}
		switch digestBytes(current) {
		case item.AfterDigest:
			states[index] = true
		case item.BeforeDigest:
			states[index] = false
		default:
			return nil, fmt.Errorf("%w: %s is neither before nor after", ErrPublicationDrift, item.Kind)
		}
	}
	return states, nil
}

func allArtifactStates(states []bool, want bool) bool {
	if len(states) != len(publicationArtifactContracts) {
		return false
	}
	for _, value := range states {
		if value != want {
			return false
		}
	}
	return true
}

func (s *PublicationStore) validateStagedBlobs(manifest publicationManifest) error {
	for _, item := range manifest.Artifacts {
		blob, err := secureReadRegular(filepath.Join(s.transactionDirectory(manifest.TransactionID), item.Blob), 0o600)
		if err != nil || digestBytes(blob) != item.AfterDigest {
			return fmt.Errorf("%w: staged %s blob is invalid", ErrPublicationInvalid, item.Kind)
		}
	}
	return nil
}

func validPublicationMode(kind string, mode fs.FileMode) bool {
	mode = mode.Perm()
	if kind == "typed-config" || kind == "managed-state" {
		return mode == 0o600
	}
	return mode == 0o600 || mode == 0o644
}

func oneOf(value string, allowed []string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func (s *PublicationStore) canonicalPath(relative string) (string, error) {
	relative = filepath.FromSlash(relative)
	if relative == "." || relative == ".." || filepath.IsAbs(relative) || len(relative) >= 3 && relative[:3] == ".."+string(filepath.Separator) {
		return "", fmt.Errorf("%w: canonical path escapes workspace", ErrPublicationInvalid)
	}
	path := filepath.Join(s.workspace, relative)
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("%w: resolve canonical parent: %v", ErrPublicationInvalid, err)
	}
	root, err := filepath.EvalSymlinks(s.workspace)
	if err != nil {
		return "", fmt.Errorf("%w: resolve workspace: %v", ErrPublicationInvalid, err)
	}
	rel, err := filepath.Rel(root, parent)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator) {
		return "", fmt.Errorf("%w: canonical parent escapes workspace", ErrPublicationInvalid)
	}
	return path, nil
}

func (s *PublicationStore) transactionDirectory(transactionID string) string {
	return filepath.Join(s.workspace, ".upmctl", "publications", transactionID)
}

func (s *PublicationStore) activePath() string {
	return filepath.Join(s.workspace, ".upmctl", "publications", "active.json")
}

func (s *PublicationStore) fencingPath(transactionID string) string {
	return filepath.Join(s.transactionDirectory(transactionID), "fencing-token")
}

func (s *PublicationStore) committed(manifest publicationManifest) (bool, error) {
	path := filepath.Join(s.transactionDirectory(manifest.TransactionID), "committed")
	raw, err := secureReadRegular(path, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !bytes.Equal(raw, []byte(manifest.Digest+"\n")) {
		return false, fmt.Errorf("%w: committed marker is invalid", ErrPublicationInvalid)
	}
	return true, nil
}

func (s *PublicationStore) loadFencingToken(transactionID string) (uint64, error) {
	raw, err := secureReadRegular(s.fencingPath(transactionID), 0o600)
	if err != nil {
		return 0, err
	}
	text := string(raw)
	if text == "" || !strings.HasSuffix(text, "\n") || strings.Count(text, "\n") != 1 {
		return 0, fmt.Errorf("invalid fencing token encoding")
	}
	value, err := strconv.ParseUint(strings.TrimSuffix(text, "\n"), 10, 64)
	if err != nil || value == 0 || !bytes.Equal(raw, fencingTokenBytes(value)) {
		return 0, fmt.Errorf("invalid fencing token encoding")
	}
	return value, nil
}

func (s *PublicationStore) advanceFencingToken(transactionID string, requested uint64) error {
	for attempt := 0; attempt < 32; attempt++ {
		currentRaw, err := secureReadRegular(s.fencingPath(transactionID), 0o600)
		if err != nil {
			return fmt.Errorf("%w: read durable fencing token", ErrPublicationInvalid)
		}
		current, err := parseFencingToken(currentRaw)
		if err != nil {
			return fmt.Errorf("%w: durable fencing token is invalid", ErrPublicationInvalid)
		}
		if requested < current {
			return fmt.Errorf("%w: resume fencing token is stale", ErrPublicationInvalid)
		}
		if requested == current {
			return nil
		}
		err = atomicCompareAndReplace(s.fencingPath(transactionID), digestBytes(currentRaw), fencingTokenBytes(requested), 0o600)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrPublicationDrift) {
			return fmt.Errorf("%w: persist fencing token: %v", ErrPublicationInvalid, err)
		}
	}
	return fmt.Errorf("%w: fencing token changed concurrently", ErrPublicationDrift)
}

// advanceFencingTokenStrict is used only by the ordinary node.remove
// continuation.  Unlike the legacy recovery helper above, it never accepts an
// equal token: every retry that needs to touch the active publication must be
// auditable as a newly acquired Environment lease.
func (s *PublicationStore) advanceFencingTokenStrict(transactionID string, requested uint64) error {
	for attempt := 0; attempt < 32; attempt++ {
		currentRaw, err := secureReadRegular(s.fencingPath(transactionID), 0o600)
		if err != nil {
			return fmt.Errorf("%w: read durable fencing token", ErrPublicationInvalid)
		}
		current, err := parseFencingToken(currentRaw)
		if err != nil {
			return fmt.Errorf("%w: durable fencing token is invalid", ErrPublicationInvalid)
		}
		if requested <= current {
			return fmt.Errorf("%w: continuation fencing token is not newer", ErrPublicationInvalid)
		}
		if err := atomicCompareAndReplace(s.fencingPath(transactionID), digestBytes(currentRaw), fencingTokenBytes(requested), 0o600); err == nil {
			return nil
		} else if !errors.Is(err, ErrPublicationDrift) {
			return fmt.Errorf("%w: persist fencing token: %v", ErrPublicationInvalid, err)
		}
	}
	return fmt.Errorf("%w: fencing token changed concurrently", ErrPublicationDrift)
}

func parseFencingToken(raw []byte) (uint64, error) {
	text := string(raw)
	if text == "" || !strings.HasSuffix(text, "\n") || strings.Count(text, "\n") != 1 {
		return 0, fmt.Errorf("invalid fencing token encoding")
	}
	value, err := strconv.ParseUint(strings.TrimSuffix(text, "\n"), 10, 64)
	if err != nil || value == 0 || !bytes.Equal(raw, fencingTokenBytes(value)) {
		return 0, fmt.Errorf("invalid fencing token encoding")
	}
	return value, nil
}

func fencingTokenBytes(value uint64) []byte {
	return []byte(strconv.FormatUint(value, 10) + "\n")
}

func digestManifest(value publicationManifest) string {
	value.Digest = ""
	raw, _ := json.Marshal(value)
	return digestBytes(raw)
}

func digestBytes(value []byte) string {
	sum := sha256.Sum256(value)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func secureReadRegular(path string, mode fs.FileMode) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Mode().Perm() != mode.Perm() {
		return nil, fmt.Errorf("unsafe file type or mode")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return nil, fmt.Errorf("file identity changed before read")
	}
	contents, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || after.Mode().Perm() != mode.Perm() {
		return nil, fmt.Errorf("file identity changed during read")
	}
	return contents, nil
}

func decodeStrictJSON(contents []byte, destination any) error {
	if err := rejectDuplicateJSONKeys(contents); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("trailing JSON value")
		}
		return fmt.Errorf("trailing JSON data: %w", err)
	}
	return nil
}

func rejectDuplicateJSONKeys(contents []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.UseNumber()
	if err := walkPublicationJSONValue(decoder); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("trailing JSON value")
		}
		return err
	}
	return nil
}

func walkPublicationJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("invalid JSON object key")
			}
			if _, duplicate := seen[key]; duplicate {
				return fmt.Errorf("duplicate JSON object key %q", key)
			}
			seen[key] = struct{}{}
			if err := walkPublicationJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := walkPublicationJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return fmt.Errorf("invalid JSON delimiter")
	}
}

func writeCreateOnly(path string, value []byte, mode fs.FileMode) error {
	if existing, err := secureReadRegular(path, mode); err == nil {
		if bytes.Equal(existing, value) {
			return nil
		}
		return fmt.Errorf("existing artifact differs")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".upmctl-create-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(value); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Link(temporaryPath, path); err != nil {
		return err
	}
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	if err := os.Remove(temporaryPath); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func atomicCompareAndReplace(path, beforeDigest string, after []byte, mode fs.FileMode) error {
	beforeInfo, err := os.Lstat(path)
	if err != nil || !beforeInfo.Mode().IsRegular() || beforeInfo.Mode().Perm() != mode.Perm() {
		return fmt.Errorf("%w: unsafe canonical artifact", ErrPublicationDrift)
	}
	before, err := os.ReadFile(path)
	if err != nil || digestBytes(before) != beforeDigest {
		return fmt.Errorf("%w: canonical artifact changed before replacement", ErrPublicationDrift)
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".upmctl-recovery-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(after); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	currentInfo, err := os.Lstat(path)
	if err != nil || !os.SameFile(beforeInfo, currentInfo) {
		return fmt.Errorf("%w: canonical artifact identity changed", ErrPublicationDrift)
	}
	current, err := os.ReadFile(path)
	if err != nil || digestBytes(current) != beforeDigest {
		return fmt.Errorf("%w: canonical artifact changed", ErrPublicationDrift)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	readback, err := secureReadRegular(path, mode)
	if err != nil || digestBytes(readback) != digestBytes(after) {
		return fmt.Errorf("publication read-back failed")
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
