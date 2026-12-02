package ui

// Переходы device_moves через P3a state machine.

import (
	"database/sql"
	"testing"

	"github.com/maeneko/forgetting/internal/migration"
)

func TestMoveStateMapping(t *testing.T) {
	for _, tc := range []struct {
		store string
		p3a   migration.State
	}{
		{movePending, migration.StateQueued},
		{moveRunning, migration.StateRekeyed},
		{moveConfirmed, migration.StateConfirmed},
		{moveFailed, migration.StateFailed},
		{moveCancelled, migration.StateSkipped},
	} {
		got, ok := migrationMoveState(tc.store)
		if !ok || got != tc.p3a {
			t.Errorf("%s → %q, %v; want %q", tc.store, got, ok, tc.p3a)
		}
		back, ok := moveStateFromMigration(tc.p3a)
		if !ok || back != tc.store {
			t.Errorf("%q → %s, %v; want %s", tc.p3a, back, ok, tc.store)
		}
	}
	if _, ok := migrationMoveState("bogus"); ok {
		t.Error("неизвестное состояние хранения прошло")
	}
	if _, ok := moveStateFromMigration("bogus"); ok {
		t.Error("неизвестное состояние P3a прошло")
	}
	if got, ok := moveStateFromMigration(migration.StateDone); !ok || got != moveConfirmed {
		t.Errorf("done → %s, %v; want %s", got, ok, moveConfirmed)
	}
}

func TestMoveTransitionAllowed(t *testing.T) {
	tests := []struct {
		from, to string
		want     bool
	}{
		{movePending, movePending, true},
		{movePending, moveRunning, true},
		{movePending, moveFailed, true},
		{movePending, moveCancelled, true},
		{movePending, moveConfirmed, false},
		{moveRunning, moveConfirmed, true},
		{moveRunning, moveFailed, true},
		{moveRunning, moveCancelled, true},
		{moveRunning, movePending, false},
		{moveConfirmed, moveFailed, true},
		{moveConfirmed, moveRunning, false},
		{moveConfirmed, moveCancelled, false},
		{moveFailed, moveRunning, true}, // retry в схеме P2 одним шагом
		{moveFailed, moveConfirmed, false},
		{moveCancelled, moveRunning, false},
		{moveCancelled, movePending, false},
		{"bogus", moveRunning, false},
		{movePending, "bogus", false},
	}
	for _, tt := range tests {
		if got := moveTransitionAllowed(tt.from, tt.to); got != tt.want {
			t.Errorf("moveTransitionAllowed(%s, %s) = %v, want %v", tt.from, tt.to, got, tt.want)
		}
	}
}

func TestUpdateDeviceMoveEnforcesTransitions(t *testing.T) {
	s, db := newNetworksSub(t)
	seedDevice(t, db)
	m := &deviceMoveRow{DeviceID: 1, ServerID: 0,
		FromSlot: sql.NullString{String: "awg1", Valid: true}, ToSlot: "sen1"}
	if err := s.createDeviceMove(m); err != nil {
		t.Fatal(err)
	}

	m.State = moveConfirmed
	if err := s.updateDeviceMove(m); err == nil {
		t.Fatal("pending → confirmed прошёл без rekey")
	}
	m.State = moveFailed
	if err := s.updateDeviceMove(m); err != nil {
		t.Fatalf("pending → failed: %v", err)
	}
	m.State = moveRunning
	if err := s.updateDeviceMove(m); err != nil {
		t.Fatalf("retry failed → running: %v", err)
	}
	m.State = moveConfirmed
	if err := s.updateDeviceMove(m); err != nil {
		t.Fatalf("running → confirmed: %v", err)
	}
	m.State = moveRunning
	if err := s.updateDeviceMove(m); err == nil {
		t.Fatal("confirmed → running прошёл назад")
	}
}
