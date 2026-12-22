package store

import (
	"errors"
	"testing"
	"time"
)

func TestVoiceSessionsLifecycleAndRetention(t *testing.T) {
	ctx := t.Context()
	s := NewMemoryStore()

	// Channel identity accepts "voice".
	ci, err := s.PutChannelIdentity(ctx, ChannelIdentity{
		Channel: "voice", ExternalUserID: "+15550001111", MemberID: "op-1", AllowedChannels: []string{"+15559990000"}, Enabled: true,
	})
	if err != nil || ci.Channel != "voice" || !ci.AllowsRoom("+15559990000") || ci.AllowsRoom("+15558880000") {
		t.Fatalf("unexpected voice channel identity: %+v (%v)", ci, err)
	}

	now := time.Now().UTC()
	active, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "call-active", Provider: "twilio", ExternalUserID: "+15550001111", MemberID: "op-1",
		Status: VoiceStatusActive, ConsentGranted: true, ConsentRecordedAt: &now,
		RetentionExpiresAt: now.Add(time.Hour), Transcript: "hello",
	})
	if err != nil || active.CallID != "call-active" {
		t.Fatalf("PutVoiceSession failed: %+v (%v)", active, err)
	}

	expired, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "call-expired", Provider: "twilio", ExternalUserID: "+15550001111", MemberID: "op-1",
		Status: VoiceStatusEnded, RetentionExpiresAt: now.Add(-time.Minute),
	})
	if err != nil || expired.CallID != "call-expired" {
		t.Fatalf("seed expired voice session failed: %+v (%v)", expired, err)
	}

	if _, err := s.GetVoiceSession(ctx, "call-expired"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for expired voice session, got %v", err)
	}
	list, err := s.ListVoiceSessions(ctx, 10)
	if err != nil || len(list) != 1 || list[0].CallID != "call-active" {
		t.Fatalf("expected only active voice session in list, got %+v (%v)", list, err)
	}

	pruned, err := s.PruneVoiceSessions(ctx, now)
	if err != nil || pruned != 1 {
		t.Fatalf("expected pruned=1, got %d (%v)", pruned, err)
	}

	// Reject invalid status or >366d retention.
	if _, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "bad", ExternalUserID: "+1", MemberID: "op", Status: "UNKNOWN",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad status, got %v", err)
	}
	if _, err := s.PutVoiceSession(ctx, VoiceSession{
		CallID: "too-long", ExternalUserID: "+1", MemberID: "op", Status: VoiceStatusActive,
		RetentionExpiresAt: now.Add(400 * 24 * time.Hour),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for excessive retention, got %v", err)
	}
}

func TestVoiceTurnAdmissionIsAtomic(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkVoiceTurnAdmission(t, NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) {
		db, err := NewPostgresStore(t.Context(), postgresTestSchema(t), postgresTestMigrations)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		checkVoiceTurnAdmission(t, db)
	})
}

func checkVoiceTurnAdmission(t *testing.T, db Store) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	if err := db.CreateMember(ctx, Member{ID: "operator", Role: "operator", Kind: "user", KeyDigest: "fixture"}); err != nil {
		t.Fatal(err)
	}
	caller := ChannelIdentity{Channel: "voice", ExternalUserID: "caller", MemberID: "operator", AllowedChannels: []string{"line"}, Enabled: true}
	if _, err := db.PutChannelIdentity(ctx, caller); err != nil {
		t.Fatal(err)
	}
	active, err := db.CommitVoiceTransition(ctx, VoiceTransition{DeliveryID: "start", Session: VoiceSession{
		CallID: "call", ExternalUserID: "caller", MemberID: "operator", RoomID: "line",
		Status: VoiceStatusActive, ConsentGranted: true, ConsentRecordedAt: &now,
	}})
	if err != nil {
		t.Fatal(err)
	}
	proposed := active
	proposed.Status = VoiceStatusResponded
	admit := func(id string) error {
		const workflow = "goal-workflow"
		return db.CreateRun(ctx, RunRecord{ID: id, WorkflowID: workflow, Status: RunQueued, CreatedAt: now,
			Definition: Definition{Workflow: WorkflowRecord{ID: workflow}, RequestedBy: "operator"},
			Admission:  RunAdmission{Voice: &VoiceTransition{Session: proposed, DeliveryID: id}},
		}, nil, nil)
	}
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 2)
	go func() { results <- result{"turn-1", admit("turn-1")} }()
	go func() { results <- result{"turn-2", admit("turn-2")} }()
	var winner, rejected string
	for range 2 {
		r := <-results
		if errors.Is(r.err, ErrConflict) && rejected == "" {
			rejected = r.id
		} else if r.err == nil && winner == "" {
			winner = r.id
		} else {
			t.Fatalf("unexpected admission result: %+v", r)
		}
	}
	linked, err := db.GetVoiceSession(ctx, active.CallID)
	if err != nil || winner == "" || rejected == "" || linked.GoalRunID != winner {
		t.Fatalf("stored goal = %q, admitted = %q, rejected = %q, err = %v", linked.GoalRunID, winner, rejected, err)
	}
	if _, err := db.GetRunSummary(ctx, rejected); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected admission left a run, err = %v", err)
	}
	if seen, err := db.VoiceDeliveryProcessed(ctx, rejected); err != nil || seen {
		t.Fatalf("rejected admission consumed the delivery: %v, err = %v", seen, err)
	}
	if seen, err := db.VoiceDeliveryProcessed(ctx, winner); err != nil || !seen {
		t.Fatalf("accepted admission has no delivery: %v, err = %v", seen, err)
	}
	proposed = linked
	if err := admit("turn-while-running"); !errors.Is(err, ErrConflict) {
		t.Fatalf("second goal during active turn returned %v", err)
	}
	closed := active
	closed.Status = VoiceStatusEnded
	closed, err = db.CommitVoiceTransition(ctx, VoiceTransition{Session: closed, DeliveryID: "end", StopCurrentGoal: true})
	if err != nil || closed.GoalRunID != winner {
		t.Fatalf("terminal transition did not preserve the concurrently linked goal: link = %q err = %v", closed.GoalRunID, err)
	}
	handoff := closed
	handoff.Status = VoiceStatusHandoffRequested
	if _, err := db.CommitVoiceTransition(ctx, VoiceTransition{Session: handoff, DeliveryID: "late-handoff", StopCurrentGoal: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("late handoff changed ended call: %v", err)
	}
	proposed = closed
	proposed.Status = VoiceStatusResponded
	if err := admit("turn-after-close"); !errors.Is(err, ErrConflict) {
		t.Fatalf("closed call reopened: %v", err)
	}
	// A stop racing the first event must either prevent admission or close the admitted call.
	first := active
	first.CallID, first.Status, first.UpdatedAt = "first-call", VoiceStatusResponded, time.Time{}
	firstStop := first
	firstStop.Status = VoiceStatusEnded
	firstAdmission := make(chan error, 1)
	go func() {
		const runID, workflow = "first-turn", "first-goal"
		firstAdmission <- db.CreateRun(ctx, RunRecord{ID: runID, WorkflowID: workflow, Status: RunQueued, CreatedAt: now,
			Definition: Definition{Workflow: WorkflowRecord{ID: workflow}, RequestedBy: "operator"},
			Admission:  RunAdmission{Voice: &VoiceTransition{Session: first, DeliveryID: runID}},
		}, nil, nil)
	}()
	stopped, err := db.CommitVoiceTransition(ctx, VoiceTransition{Session: firstStop, DeliveryID: "first-end", StopCurrentGoal: true})
	admissionErr := <-firstAdmission
	if err != nil || stopped.Status != VoiceStatusEnded {
		t.Fatalf("concurrent first terminal event failed: status = %q, err = %v", stopped.Status, err)
	}
	if admissionErr == nil && stopped.GoalRunID != "first-turn" {
		t.Fatalf("stop lost initially admitted goal: link = %q", stopped.GoalRunID)
	}
	if admissionErr != nil && !errors.Is(admissionErr, ErrConflict) {
		t.Fatalf("racing admission = %v", admissionErr)
	}

	caller.MemberID = "owner"
	if _, err := db.PutChannelIdentity(ctx, caller); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CommitVoiceTransition(ctx, VoiceTransition{Session: closed, DeliveryID: "old-caller-event"}); !errors.Is(err, ErrAdmissionActor) {
		t.Fatalf("old caller kept authorizing events after remapping: %v", err)
	}
}
