package main

import (
	"testing"
	"time"
)

func TestZipTime(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "")
	if got, _ := zipTime(""); !got.Equal(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("default %v", got)
	}
	t.Setenv("SOURCE_DATE_EPOCH", "1798106400")
	if got, _ := zipTime(""); got.Unix() != 1798106400 {
		t.Errorf("SOURCE_DATE_EPOCH %v", got)
	}
	if got, _ := zipTime("2026-12-24T10:00:00Z"); !got.Equal(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("-mtime %v", got)
	}
	if _, err := zipTime("yesterday"); err == nil {
		t.Error("bad -mtime accepted")
	}
	t.Setenv("SOURCE_DATE_EPOCH", "x")
	if _, err := zipTime(""); err == nil {
		t.Error("bad SOURCE_DATE_EPOCH accepted")
	}
}
