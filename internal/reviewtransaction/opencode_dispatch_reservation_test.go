package reviewtransaction

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// openCodeDispatchSlotPath recomputes the on-disk reservation path for one
// lens slot exactly the way ReserveOpenCodeLensDispatch derives it, so the
// test can observe the filesystem reservation directly.
func openCodeDispatchSlotPath(t *testing.T, store CompactStore, subject ArtifactSubject) string {
	t.Helper()
	key := sha256.Sum256([]byte(subject.AuthorityRevision + "\x00" + subject.TargetIdentity + "\x00" + subject.Lens))
	return filepath.Join(store.Dir, openCodeLensDispatchDirectory, hex.EncodeToString(key[:]))
}

// TestWithdrawUnachievableLensAttemptReleasesOpenCodeDispatchSlot is the
// reviewtransaction-level regression for issue #6358: a reviewer relay that
// dies after ReserveOpenCodeLensDispatch authorized the slot but before any
// capture leaves an empty reservation directory on disk. Only withdrawal of
// the operator's unachievable declaration (declare + --withdraw=true) can
// recover that slot, so the withdrawal must release the reservation -- a
// missing reservation stays a no-op -- and a fresh dispatch must then be
// able to reserve the same slot again.
func TestWithdrawUnachievableLensAttemptReleasesOpenCodeDispatchSlot(t *testing.T) {
	repo := initSnapshotRepo(t)
	writeSnapshotFile(t, repo, "tracked.txt", "candidate\n")
	state := newUnachievableLensFixtureState(t, repo, "opencode-slot-release-withdraw")
	state, store := startReviewingCompactAuthority(t, repo, state)

	frozen, err := (SnapshotBuilder{Repo: store.repo}).FrozenCandidateContext(context.Background(), state.InitialSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := NewArtifactSubject(state, state.CapturePhaseRevision, frozen, state.SelectedLenses[0], 0, "")
	if err != nil {
		t.Fatal(err)
	}

	// The relay reserves the slot, then dies mid-flight without a capture.
	if err := store.ReserveOpenCodeLensDispatch(context.Background(), subject); err != nil {
		t.Fatalf("reserve the lens dispatch slot: %v", err)
	}
	slotPath := openCodeDispatchSlotPath(t, store, subject)
	if _, err := os.Stat(slotPath); err != nil {
		t.Fatalf("reserved slot must exist on disk: %v", err)
	}

	// The operator declares the outcome unachievable and withdraws the
	// declaration to relaunch the slot.
	if _, err := store.RecordUnachievableLensAttempt(context.Background(), CompactUnachievableLensAttemptRequest{
		ExpectedRevision: state.CapturePhaseRevision, TargetIdentity: state.InitialSnapshot.Identity,
		Lens: state.SelectedLenses[0], SelectedOrder: 0, SubjectHash: subject.SubjectHash,
		Reason: "relay_transport_bound_exceeded", Detail: "dispatch died before capture (#6358)",
	}); err != nil {
		t.Fatal(err)
	}
	removed, err := store.WithdrawUnachievableLensAttempt(context.Background(), CompactUnachievableLensWithdrawalRequest{
		ExpectedRevision: state.CapturePhaseRevision, TargetIdentity: state.InitialSnapshot.Identity, SubjectHash: subject.SubjectHash,
	})
	if err != nil || !removed {
		t.Fatalf("withdraw the declared slot: removed=%t err=%v", removed, err)
	}

	// The reservation must be gone, or the relaunch is refused forever with
	// lens_already_in_progress.
	if _, statErr := os.Stat(slotPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("withdrawal must release the dispatch slot, got stat error %v", statErr)
	}

	// The relaunched dispatch can claim the same slot again.
	if err := store.ReserveOpenCodeLensDispatch(context.Background(), subject); err != nil {
		t.Fatalf("relaunch after withdrawal must reserve the released slot: %v", err)
	}

	// A withdrawal with no reservation on disk stays the documented no-op:
	// the same flow over a slot whose relay never reserved anything must
	// neither fail nor fabricate a reservation.
	cleanSubject, err := NewArtifactSubject(state, state.CapturePhaseRevision, frozen, state.SelectedLenses[1], 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordUnachievableLensAttempt(context.Background(), CompactUnachievableLensAttemptRequest{
		ExpectedRevision: state.CapturePhaseRevision, TargetIdentity: state.InitialSnapshot.Identity,
		Lens: state.SelectedLenses[1], SelectedOrder: 1, SubjectHash: cleanSubject.SubjectHash,
		Reason: "relay_transport_bound_exceeded",
	}); err != nil {
		t.Fatal(err)
	}
	removed, err = store.WithdrawUnachievableLensAttempt(context.Background(), CompactUnachievableLensWithdrawalRequest{
		ExpectedRevision: state.CapturePhaseRevision, TargetIdentity: state.InitialSnapshot.Identity, SubjectHash: cleanSubject.SubjectHash,
	})
	if err != nil || !removed {
		t.Fatalf("withdraw a declared slot with no reservation: removed=%t err=%v", removed, err)
	}
}
