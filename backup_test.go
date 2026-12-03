package main

import "testing"

func TestBackupRoundtrip(t *testing.T) {
	store = &Store{NextUserID: 2, NextJobID: 3}
	data, err := makeBackupBytes("backup123")
	if err != nil {
		t.Fatal(err)
	}
	s, err := parseBackupBytes(data, "backup123")
	if err != nil {
		t.Fatal("parse failed:", err)
	}
	if s.NextJobID != 3 {
		t.Fatalf("wrong store: %+v", s)
	}
	if _, err := parseBackupBytes(data, "wrong"); err == nil {
		t.Fatal("wrong password should fail")
	}
}
