package database

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type commitResultTx struct {
	pgx.Tx
	err error
}

func (tx commitResultTx) Commit(context.Context) error { return tx.err }

func TestCommitTSIGChangeSeparatesRollbackFromUncertainty(t *testing.T) {
	t.Parallel()
	if err := commitTSIGChange(t.Context(), commitResultTx{}, "change"); err != nil {
		t.Fatalf("committed: %v", err)
	}
	for _, tt := range []struct {
		name      string
		err       error
		want, not error
	}{
		{"rolled back", pgx.ErrTxCommitRollback, ErrAuditUnavailable, ErrCommitUncertain},
		{"connection lost", io.ErrUnexpectedEOF, ErrCommitUncertain, ErrAuditUnavailable},
		{"cancelled", context.Canceled, ErrCommitUncertain, ErrAuditUnavailable},
	} {
		err := commitTSIGChange(t.Context(), commitResultTx{err: tt.err}, "change")
		if !errors.Is(err, tt.want) || errors.Is(err, tt.not) {
			t.Errorf("%s: error = %v, want %v and not %v", tt.name, err, tt.want, tt.not)
		}
	}
}

func TestValidTSIGKeyDescription(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		value string
		want  bool
	}{
		{"plain", "site A secondary", true},
		{"control and line breaks", "line one\r\nline\ttwo\x01", true},
		{"multibyte at limit", strings.Repeat("é", 1024), true},
		{"empty", "", false},
		{"over limit", strings.Repeat("a", 1025), false},
		{"invalid UTF-8", "a\xffb", false},
		{"NUL inside", "a\x00b", false},
		{"only NUL", "\x00", false},
	} {
		if got := ValidTSIGKeyDescription(tt.value); got != tt.want {
			t.Errorf("%s: ValidTSIGKeyDescription(%q) = %t, want %t", tt.name, tt.value, got, tt.want)
		}
	}
}
