package noderecovery

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestPublicationRollsForwardAfterEveryArtifactCrash(t *testing.T) {
	for crashAfter := 0; crashAfter < 4; crashAfter++ {
		t.Run(artifactKinds[crashAfter], func(t *testing.T) {
			workspace, publication := publicationFixture(t)
			store := NewPublicationStore(workspace)
			if _, err := store.Prepare(publication); err != nil {
				t.Fatalf("Prepare() error = %v", err)
			}

			published := 0
			store.afterPublish = func(string) error {
				published++
				if published == crashAfter+1 {
					return errInjectedCrash
				}
				return nil
			}
			if _, err := store.Reconcile(publication.TransactionID); !errors.Is(err, errInjectedCrash) {
				t.Fatalf("first Reconcile() error = %v, want injected crash", err)
			}

			resumed := NewPublicationStore(workspace)
			outcome, err := resumed.Reconcile(publication.TransactionID)
			if err != nil {
				t.Fatalf("resumed Reconcile() error = %v", err)
			}
			if !outcome.Committed || outcome.Published != 4 || outcome.ManifestDigest == "" {
				t.Fatalf("outcome = %#v", outcome)
			}
			manifest, err := resumed.loadManifest(publication.TransactionID)
			if err != nil || outcome.ManifestDigest != manifest.Digest {
				t.Fatalf("outcome manifest digest = %q, manifest = %#v, err = %v", outcome.ManifestDigest, manifest, err)
			}
			assertPublicationAfter(t, publication)
		})
	}
}

func TestPublicationEmitsDeterministicCrashCheckpoints(t *testing.T) {
	workspace, publication := publicationFixture(t)
	original := publicationCrashCheckpoint
	t.Cleanup(func() { publicationCrashCheckpoint = original })

	var checkpoints []string
	publicationCrashCheckpoint = func(checkpoint, environmentID string) {
		if environmentID != publication.EnvironmentID {
			t.Fatalf("checkpoint environment = %q, want %q", environmentID, publication.EnvironmentID)
		}
		checkpoints = append(checkpoints, checkpoint)
	}

	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if _, err := store.Reconcile(publication.TransactionID); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	want := []string{"PREPARED", "ACTIVE_MIXED", "ACTIVE_ALL_AFTER", "COMMITTED_ACTIVE", "COMMITTED"}
	if strings.Join(checkpoints, ",") != strings.Join(want, ",") {
		t.Fatalf("crash checkpoints = %v, want %v", checkpoints, want)
	}
}

func TestPublicationAdoptsEveryBeforeAfterSubset(t *testing.T) {
	for mask := 0; mask < 1<<4; mask++ {
		workspace, publication := publicationFixture(t)
		store := NewPublicationStore(workspace)
		if _, err := store.Prepare(publication); err != nil {
			t.Fatalf("Prepare(mask=%d) error = %v", mask, err)
		}
		for index, artifact := range publication.Artifacts {
			if mask&(1<<index) != 0 {
				if err := os.WriteFile(artifact.Path, artifact.After, artifact.Mode); err != nil {
					t.Fatalf("seed after artifact: %v", err)
				}
			}
		}
		outcome, err := NewPublicationStore(workspace).Reconcile(publication.TransactionID)
		if err != nil {
			t.Fatalf("Reconcile(mask=%d) error = %v", mask, err)
		}
		if !outcome.Committed {
			t.Fatalf("Reconcile(mask=%d) outcome = %#v", mask, outcome)
		}
		assertPublicationAfter(t, publication)
	}
}

func TestPublicationRejectsThirdDigestWithoutFurtherWrites(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if err := os.WriteFile(publication.Artifacts[1].Path, []byte("manual drift\n"), 0o600); err != nil {
		t.Fatalf("write drift: %v", err)
	}
	beforeInventory, err := os.ReadFile(publication.Artifacts[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reconcile(publication.TransactionID); !errors.Is(err, ErrPublicationDrift) {
		t.Fatalf("Reconcile() error = %v, want ErrPublicationDrift", err)
	}
	afterInventory, err := os.ReadFile(publication.Artifacts[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterInventory) != string(beforeInventory) {
		t.Fatalf("artifact preceding drift was modified")
	}
}

func TestPublicationRequiresManagedStateLast(t *testing.T) {
	workspace, publication := publicationFixture(t)
	publication.Artifacts[0], publication.Artifacts[3] = publication.Artifacts[3], publication.Artifacts[0]
	if _, err := NewPublicationStore(workspace).Prepare(publication); !errors.Is(err, ErrPublicationInvalid) {
		t.Fatalf("Prepare() error = %v, want ErrPublicationInvalid", err)
	}
}

func TestPublicationAllowsSafeNoopAndReadOnlyLegacyModes(t *testing.T) {
	workspace, publication := publicationFixture(t)
	publication.Artifacts[0].Mode = 0o644
	if err := os.Chmod(publication.Artifacts[0].Path, 0o644); err != nil {
		t.Fatal(err)
	}
	publication.Artifacts[1].After = append([]byte(nil), publication.Artifacts[1].Before...)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	outcome, err := store.Reconcile(publication.TransactionID)
	if err != nil || !outcome.Committed {
		t.Fatalf("Reconcile() = %#v, %v", outcome, err)
	}
	assertPublicationAfter(t, publication)
}

func TestPublicationResumeRequiresRootIdentityAndMonotonicFencing(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.Resume(publication.TransactionID, publication.OperationID+"-wrong", publication.EnvironmentID, publication.Target, publication.FencingToken+1); !found || !errors.Is(err, ErrPublicationInvalid) {
		t.Fatalf("wrong identity Resume() found=%v err=%v", found, err)
	}
	if _, found, err := store.Resume(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, publication.FencingToken-1); !found || !errors.Is(err, ErrPublicationInvalid) {
		t.Fatalf("stale fencing Resume() found=%v err=%v", found, err)
	}
	outcome, found, err := store.Resume(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, publication.FencingToken+1)
	if err != nil || !found || !outcome.Committed {
		t.Fatalf("Resume() = %#v, %v, %v", outcome, found, err)
	}
	if _, found, err := store.Resume(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, publication.FencingToken); !found || !errors.Is(err, ErrPublicationInvalid) {
		t.Fatalf("old fencing Resume() after advancement found=%v err=%v", found, err)
	}
}

func TestPublicationManifestV2BindsOriginalFence(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	outcome, err := store.Prepare(publication)
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	manifest, err := store.loadManifest(publication.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	want := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
	if manifest.SchemaVersion != 2 || manifest.LockID != want.LockID || manifest.FencingToken != want.Token {
		t.Fatalf("manifest original fence = %#v, want schema v2 and %#v", manifest, want)
	}
	if outcome.OriginalFencing != want || outcome.EffectiveFencing != want {
		t.Fatalf("Prepare() fencing = original %#v effective %#v, want %#v", outcome.OriginalFencing, outcome.EffectiveFencing, want)
	}
}

func TestInspectNodeRemoveRequiresExactOriginalFencing(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	original := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
	status, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original)
	if err != nil || !found || status.State != PublicationActive || !status.AllBefore || status.AllAfter || status.Outcome.OriginalFencing != original || status.Outcome.EffectiveFencing != original {
		t.Fatalf("InspectNodeRemove() = %#v, %v, %v", status, found, err)
	}

	for _, test := range []struct {
		name  string
		fence Fencing
	}{
		{name: "wrong lock ID", fence: Fencing{LockID: "lock-" + strings.Repeat("d", 64), Token: publication.FencingToken}},
		{name: "wrong original token", fence: Fencing{LockID: publication.LockID, Token: publication.FencingToken + 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, test.fence); !found || !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("InspectNodeRemove() found=%v err=%v, want exact original-fence rejection", found, err)
			}
			assertPublicationBefore(t, publication)
		})
	}
}

func TestResumeNodeRemoveRequiresSameLockAndStrictlyHigherToken(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	original := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
	for _, test := range []struct {
		name         string
		continuation Fencing
	}{
		{name: "wrong continuation lock ID", continuation: Fencing{LockID: "lock-" + strings.Repeat("e", 64), Token: publication.FencingToken + 1}},
		{name: "equal continuation token", continuation: original},
		{name: "stale continuation token", continuation: Fencing{LockID: publication.LockID, Token: publication.FencingToken - 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, found, err := store.ResumeNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original, test.continuation); !found || !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("ResumeNodeRemove() found=%v err=%v, want continuation-fence rejection", found, err)
			}
			current, err := store.loadFencingToken(publication.TransactionID)
			if err != nil || current != original.Token {
				t.Fatalf("durable fencing token = %d, %v, want %d", current, err, original.Token)
			}
			assertPublicationBefore(t, publication)
		})
	}

	continuation := Fencing{LockID: publication.LockID, Token: publication.FencingToken + 1}
	outcome, found, err := store.ResumeNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original, continuation)
	if err != nil || !found || !outcome.Committed || outcome.OriginalFencing != original || outcome.EffectiveFencing != continuation {
		t.Fatalf("ResumeNodeRemove() = %#v, %v, %v", outcome, found, err)
	}
	assertPublicationAfter(t, publication)
}

func TestResumeNodeRemoveRollsForwardPreparedAllBefore(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.activePath()); err != nil {
		t.Fatalf("remove active marker for prepared crash point: %v", err)
	}
	original := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
	status, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original)
	if err != nil || !found || status.State != PublicationPrepared || !status.AllBefore || status.AllAfter {
		t.Fatalf("InspectNodeRemove() = %#v, %v, %v, want PREPARED", status, found, err)
	}
	if _, err := os.Lstat(store.activePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("InspectNodeRemove() recreated active marker: %v", err)
	}

	continuation := Fencing{LockID: publication.LockID, Token: publication.FencingToken + 1}
	outcome, found, err := store.ResumeNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original, continuation)
	if err != nil || !found || !outcome.Committed || outcome.OriginalFencing != original || outcome.EffectiveFencing != continuation {
		t.Fatalf("ResumeNodeRemove() = %#v, %v, %v", outcome, found, err)
	}
	if _, err := os.Lstat(store.activePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active marker remains after prepared roll-forward: %v", err)
	}
	assertPublicationAfter(t, publication)
}

func TestResumeNodeRemoveClearsMatchingActiveMarkerAfterCommit(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	if outcome, err := store.Reconcile(publication.TransactionID); err != nil || !outcome.Committed {
		t.Fatalf("initial Reconcile() = %#v, %v", outcome, err)
	}
	manifest, err := store.loadManifest(publication.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	active, err := json.Marshal(activePublication{TransactionID: publication.TransactionID, ManifestDigest: manifest.Digest})
	if err != nil {
		t.Fatal(err)
	}
	mustWritePublicationTestFile(t, store.activePath(), append(active, '\n'), 0o600)

	original := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
	status, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original)
	if err != nil || !found || status.State != PublicationCommittedActive || status.AllBefore || !status.AllAfter || !status.Outcome.Committed {
		t.Fatalf("InspectNodeRemove() = %#v, %v, %v, want COMMITTED_ACTIVE", status, found, err)
	}
	continuation := Fencing{LockID: publication.LockID, Token: publication.FencingToken + 1}
	outcome, found, err := store.ResumeNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original, continuation)
	if err != nil || !found || !outcome.Committed || outcome.OriginalFencing != original || outcome.EffectiveFencing != continuation {
		t.Fatalf("ResumeNodeRemove() = %#v, %v, %v", outcome, found, err)
	}
	if _, err := os.Lstat(store.activePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("matching stale active marker remains: %v", err)
	}
	if current, err := store.loadFencingToken(publication.TransactionID); err != nil || current != continuation.Token {
		t.Fatalf("durable fencing token = %d, %v, want %d", current, err, continuation.Token)
	}
	assertPublicationAfter(t, publication)
}

func TestInspectAndResumeNodeRemoveRejectCommittedStagedBlobDrift(t *testing.T) {
	for _, state := range []PublicationState{PublicationCommitted, PublicationCommittedActive} {
		t.Run(string(state), func(t *testing.T) {
			workspace, publication := publicationFixture(t)
			store := NewPublicationStore(workspace)
			if _, err := store.Prepare(publication); err != nil {
				t.Fatal(err)
			}
			if outcome, err := store.Reconcile(publication.TransactionID); err != nil || !outcome.Committed {
				t.Fatalf("initial Reconcile() = %#v, %v", outcome, err)
			}
			if state == PublicationCommittedActive {
				manifest, err := store.loadManifest(publication.TransactionID)
				if err != nil {
					t.Fatal(err)
				}
				active, err := json.Marshal(activePublication{TransactionID: publication.TransactionID, ManifestDigest: manifest.Digest})
				if err != nil {
					t.Fatal(err)
				}
				mustWritePublicationTestFile(t, store.activePath(), append(active, '\n'), 0o600)
			}

			manifest, err := store.loadManifest(publication.TransactionID)
			if err != nil {
				t.Fatal(err)
			}
			blobPath := filepath.Join(store.transactionDirectory(publication.TransactionID), manifest.Artifacts[0].Blob)
			forged := []byte("forged committed staged inventory\n")
			mustWritePublicationTestFile(t, blobPath, forged, 0o600)
			activeBefore, activeErrBefore := os.ReadFile(store.activePath())

			original := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
			continuation := Fencing{LockID: publication.LockID, Token: publication.FencingToken + 1}
			if _, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original); !found || !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("InspectNodeRemove() found=%v err=%v, want committed staged-blob rejection", found, err)
			}
			if _, found, err := store.ResumeNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original, continuation); !found || !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("ResumeNodeRemove() found=%v err=%v, want committed staged-blob rejection", found, err)
			}
			if current, err := store.loadFencingToken(publication.TransactionID); err != nil || current != original.Token {
				t.Fatalf("durable fencing token = %d, %v, want %d", current, err, original.Token)
			}
			blobAfter, err := os.ReadFile(blobPath)
			if err != nil || string(blobAfter) != string(forged) {
				t.Fatalf("failed continuation changed staged blob: %q, %v", blobAfter, err)
			}
			activeAfter, activeErrAfter := os.ReadFile(store.activePath())
			activeUnchanged := activeErrBefore == nil && activeErrAfter == nil && string(activeAfter) == string(activeBefore)
			activeAbsent := errors.Is(activeErrBefore, os.ErrNotExist) && errors.Is(activeErrAfter, os.ErrNotExist)
			if !activeUnchanged && !activeAbsent {
				t.Fatalf("failed continuation changed active marker: before=%q/%v after=%q/%v", activeBefore, activeErrBefore, activeAfter, activeErrAfter)
			}
			assertPublicationAfter(t, publication)
		})
	}
}

func TestInspectNodeRemoveClassifiesAllAfterActiveCrashWindow(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	if outcome, err := store.Reconcile(publication.TransactionID); err != nil || !outcome.Committed {
		t.Fatalf("initial Reconcile() = %#v, %v", outcome, err)
	}
	manifest, err := store.loadManifest(publication.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(store.transactionDirectory(publication.TransactionID), "committed")); err != nil {
		t.Fatal(err)
	}
	active, err := json.Marshal(activePublication{TransactionID: publication.TransactionID, ManifestDigest: manifest.Digest})
	if err != nil {
		t.Fatal(err)
	}
	mustWritePublicationTestFile(t, store.activePath(), append(active, '\n'), 0o600)

	status, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, Fencing{LockID: publication.LockID, Token: publication.FencingToken})
	if err != nil || !found || status.State != PublicationActive || !status.AllAfter || status.Outcome.Committed {
		t.Fatalf("InspectNodeRemove() = %#v, %v, %v, want ACTIVE all-after crash window", status, found, err)
	}
}

func TestInspectAndResumeNodeRemoveFailClosedForInvalidArtifactOrMarker(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *PublicationStore, Publication)
	}{
		{
			name: "staged artifact",
			mutate: func(t *testing.T, store *PublicationStore, publication Publication) {
				t.Helper()
				manifest, err := store.loadManifest(publication.TransactionID)
				if err != nil {
					t.Fatal(err)
				}
				mustWritePublicationTestFile(t, filepath.Join(store.transactionDirectory(publication.TransactionID), manifest.Artifacts[0].Blob), []byte("forged staged inventory\n"), 0o600)
			},
		},
		{
			name: "active marker",
			mutate: func(t *testing.T, store *PublicationStore, publication Publication) {
				t.Helper()
				forged, err := json.Marshal(activePublication{TransactionID: publication.TransactionID, ManifestDigest: "sha256:" + strings.Repeat("0", 64)})
				if err != nil {
					t.Fatal(err)
				}
				mustWritePublicationTestFile(t, store.activePath(), append(forged, '\n'), 0o600)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace, publication := publicationFixture(t)
			store := NewPublicationStore(workspace)
			if _, err := store.Prepare(publication); err != nil {
				t.Fatal(err)
			}
			test.mutate(t, store, publication)
			original := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
			continuation := Fencing{LockID: publication.LockID, Token: publication.FencingToken + 1}
			if _, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original); !found || !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("InspectNodeRemove() found=%v err=%v, want fail-closed invalid publication", found, err)
			}
			if _, found, err := store.ResumeNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original, continuation); !found || !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("ResumeNodeRemove() found=%v err=%v, want fail-closed invalid publication", found, err)
			}
			current, err := store.loadFencingToken(publication.TransactionID)
			if err != nil || current != original.Token {
				t.Fatalf("durable fencing token = %d, %v, want %d", current, err, original.Token)
			}
			assertPublicationBefore(t, publication)
		})
	}
}

func TestInspectAndResumeNodeRemoveFailClosedForThirdCanonicalArtifactDigest(t *testing.T) {
	workspace, publication := publicationFixture(t)
	store := NewPublicationStore(workspace)
	if _, err := store.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	forged := []byte("manual canonical artifact drift\n")
	if err := os.WriteFile(publication.Artifacts[0].Path, forged, publication.Artifacts[0].Mode); err != nil {
		t.Fatal(err)
	}
	original := Fencing{LockID: publication.LockID, Token: publication.FencingToken}
	continuation := Fencing{LockID: publication.LockID, Token: publication.FencingToken + 1}
	if _, found, err := store.InspectNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original); !found || !errors.Is(err, ErrPublicationDrift) {
		t.Fatalf("InspectNodeRemove() found=%v err=%v, want fail-closed artifact drift", found, err)
	}
	if _, found, err := store.ResumeNodeRemove(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, original, continuation); !found || !errors.Is(err, ErrPublicationDrift) {
		t.Fatalf("ResumeNodeRemove() found=%v err=%v, want fail-closed artifact drift", found, err)
	}
	contents, err := os.ReadFile(publication.Artifacts[0].Path)
	if err != nil || string(contents) != string(forged) {
		t.Fatalf("drifted artifact was changed by failed resume: %q, %v", contents, err)
	}
	for _, artifact := range publication.Artifacts[1:] {
		contents, err := os.ReadFile(artifact.Path)
		if err != nil || string(contents) != string(artifact.Before) {
			t.Fatalf("unrelated %s artifact was changed by failed resume: %q, %v", artifact.Kind, contents, err)
		}
	}
	if current, err := store.loadFencingToken(publication.TransactionID); err != nil || current != original.Token {
		t.Fatalf("durable fencing token = %d, %v, want %d", current, err, original.Token)
	}
}

func TestPublicationRejectsInvalidCommittedMarker(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string)
	}{
		{"wrong contents", func(t *testing.T, path string) {
			t.Helper()
			mustWritePublicationTestFile(t, path, []byte("sha256:"+strings.Repeat("0", 64)+"\n"), 0o600)
		}},
		{"wrong mode", func(t *testing.T, path string) {
			t.Helper()
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory", func(t *testing.T, path string) {
			t.Helper()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, path string) {
			t.Helper()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "committed")
			mustWritePublicationTestFile(t, outside, []byte("forged\n"), 0o600)
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace, publication := publicationFixture(t)
			store := NewPublicationStore(workspace)
			if _, err := store.Prepare(publication); err != nil {
				t.Fatal(err)
			}
			if outcome, err := store.Reconcile(publication.TransactionID); err != nil || !outcome.Committed {
				t.Fatalf("initial Reconcile() = %#v, %v", outcome, err)
			}
			committed := filepath.Join(store.transactionDirectory(publication.TransactionID), "committed")
			test.mutate(t, committed)
			if _, err := store.Reconcile(publication.TransactionID); !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("Reconcile() error = %v, want ErrPublicationInvalid", err)
			}
		})
	}
}

func TestPublicationRejectsStrictAndSemanticManifestViolations(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *PublicationStore, publicationManifest)
	}{
		{
			name: "unknown field",
			mutate: func(t *testing.T, store *PublicationStore, manifest publicationManifest) {
				t.Helper()
				path := filepath.Join(store.transactionDirectory(manifest.TransactionID), "manifest.json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				raw = []byte(strings.Replace(string(raw), "{\n", "{\n  \"unknown\": true,\n", 1))
				mustWritePublicationTestFile(t, path, raw, 0o600)
			},
		},
		{
			name: "duplicate key",
			mutate: func(t *testing.T, store *PublicationStore, manifest publicationManifest) {
				t.Helper()
				path := filepath.Join(store.transactionDirectory(manifest.TransactionID), "manifest.json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				needle := "  \"operationId\": \"" + manifest.OperationID + "\",\n"
				raw = []byte(strings.Replace(string(raw), needle, needle+needle, 1))
				mustWritePublicationTestFile(t, path, raw, 0o600)
			},
		},
		{
			name: "wrong kind order",
			mutate: func(t *testing.T, store *PublicationStore, manifest publicationManifest) {
				manifest.Artifacts[0].Kind = "legacy-config"
				writeTamperedManifest(t, store, manifest)
			},
		},
		{
			name: "wrong canonical path",
			mutate: func(t *testing.T, store *PublicationStore, manifest publicationManifest) {
				extra := filepath.Join(store.workspace, "inventory", "alternate")
				mustWritePublicationTestFile(t, extra, []byte("before-inventory\n"), 0o600)
				manifest.Artifacts[0].RelativePath = "inventory/alternate"
				writeTamperedManifest(t, store, manifest)
			},
		},
		{
			name: "wrong mode",
			mutate: func(t *testing.T, store *PublicationStore, manifest publicationManifest) {
				path, err := store.canonicalPath(manifest.Artifacts[0].RelativePath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0o755); err != nil {
					t.Fatal(err)
				}
				manifest.Artifacts[0].Mode = 0o755
				writeTamperedManifest(t, store, manifest)
			},
		},
		{
			name: "wrong blob path",
			mutate: func(t *testing.T, store *PublicationStore, manifest publicationManifest) {
				manifest.Artifacts[0].Blob = manifest.Artifacts[1].Blob
				manifest.Artifacts[0].AfterDigest = manifest.Artifacts[1].AfterDigest
				writeTamperedManifest(t, store, manifest)
			},
		},
		{
			name: "malformed digest",
			mutate: func(t *testing.T, store *PublicationStore, manifest publicationManifest) {
				manifest.Artifacts[0].BeforeDigest = "sha256:not-a-digest"
				writeTamperedManifest(t, store, manifest)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace, publication := publicationFixture(t)
			store := NewPublicationStore(workspace)
			if _, err := store.Prepare(publication); err != nil {
				t.Fatal(err)
			}
			manifest, err := store.loadManifest(publication.TransactionID)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(t, store, manifest)
			if _, err := store.Reconcile(publication.TransactionID); !errors.Is(err, ErrPublicationInvalid) {
				t.Fatalf("Reconcile() error = %v, want ErrPublicationInvalid", err)
			}
			assertPublicationBefore(t, publication)
		})
	}
}

func TestPublicationConcurrentResumePersistsHighestFencingToken(t *testing.T) {
	workspace, publication := publicationFixture(t)
	if _, err := NewPublicationStore(workspace).Prepare(publication); err != nil {
		t.Fatal(err)
	}

	tokens := []uint64{publication.FencingToken + 1, publication.FencingToken + 2, publication.FencingToken + 3, publication.FencingToken + 4}
	start := make(chan struct{})
	var wait sync.WaitGroup
	for _, token := range tokens {
		token := token
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, _, _ = NewPublicationStore(workspace).Resume(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, token)
		}()
	}
	close(start)
	wait.Wait()

	highest := tokens[len(tokens)-1]
	if _, found, err := NewPublicationStore(workspace).Resume(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, highest); !found || err != nil {
		t.Fatalf("highest fencing Resume() found=%v err=%v", found, err)
	}
	if _, found, err := NewPublicationStore(workspace).Resume(publication.TransactionID, publication.OperationID, publication.EnvironmentID, publication.Target, highest-1); !found || !errors.Is(err, ErrPublicationInvalid) {
		t.Fatalf("stale concurrent fencing Resume() found=%v err=%v", found, err)
	}
}

var errInjectedCrash = errors.New("injected crash")

var artifactKinds = []string{"inventory", "legacy-config", "typed-config", "managed-state"}

func publicationFixture(t *testing.T) (string, Publication) {
	t.Helper()
	workspace := t.TempDir()
	paths := []string{
		filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory"),
		filepath.Join(workspace, "vagrant", "config.rb"),
		filepath.Join(workspace, ".upmctl", "environment-config.json"),
		filepath.Join(workspace, ".upmctl", "state.json"),
	}
	artifacts := make([]ArtifactTransition, 0, len(paths))
	for index, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		before := []byte("before-" + artifactKinds[index] + "\n")
		if err := os.WriteFile(path, before, 0o600); err != nil {
			t.Fatal(err)
		}
		artifacts = append(artifacts, ArtifactTransition{Kind: artifactKinds[index], Path: path, Mode: 0o600, Before: before, After: []byte("after-" + artifactKinds[index] + "\n")})
	}
	return workspace, Publication{
		TransactionID: "recovery-publication-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		OperationID:   "operation-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		EnvironmentID: "env-publication-test",
		Target:        "k8s-5",
		LockID:        "lock-" + strings.Repeat("c", 64),
		FencingToken:  7,
		Artifacts:     artifacts,
	}
}

func writeTamperedManifest(t *testing.T, store *PublicationStore, manifest publicationManifest) {
	t.Helper()
	manifest.Digest = digestManifest(manifest)
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	mustWritePublicationTestFile(t, filepath.Join(store.transactionDirectory(manifest.TransactionID), "manifest.json"), raw, 0o600)
	active, err := json.Marshal(activePublication{TransactionID: manifest.TransactionID, ManifestDigest: manifest.Digest})
	if err != nil {
		t.Fatal(err)
	}
	mustWritePublicationTestFile(t, store.activePath(), append(active, '\n'), 0o600)
}

func mustWritePublicationTestFile(t *testing.T, path string, value []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, value, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func assertPublicationBefore(t *testing.T, publication Publication) {
	t.Helper()
	for _, artifact := range publication.Artifacts {
		value, err := os.ReadFile(artifact.Path)
		if err != nil {
			t.Fatalf("read %s: %v", artifact.Kind, err)
		}
		if string(value) != string(artifact.Before) {
			t.Fatalf("%s = %q, want original %q", artifact.Kind, value, artifact.Before)
		}
	}
}

func assertPublicationAfter(t *testing.T, publication Publication) {
	t.Helper()
	for _, artifact := range publication.Artifacts {
		value, err := os.ReadFile(artifact.Path)
		if err != nil {
			t.Fatalf("read %s: %v", artifact.Kind, err)
		}
		if string(value) != string(artifact.After) {
			t.Fatalf("%s = %q, want %q", artifact.Kind, value, artifact.After)
		}
	}
}
