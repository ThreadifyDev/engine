package postgres

import (
	"errors"
	"testing"

	shderrors "threadify-go/shared/errors"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRulebookErrDuplicateName(t *testing.T) {
	for _, constraint := range []string{
		constrRulebookNameActive,
		constrRulebookNameCompanyActive,
		constrUniqueRulebookName,
	} {
		t.Run(constraint, func(t *testing.T) {
			err := rulebookErr(&pgconn.PgError{Code: pgerrcode.UniqueViolation, ConstraintName: constraint})
			if !errors.Is(err, shderrors.ErrRulebookAlreadyExists) {
				t.Fatalf("duplicate name error was not mapped: %v", err)
			}
		})
	}

	err := rulebookErr(&pgconn.PgError{Code: pgerrcode.UniqueViolation, ConstraintName: "rulebooks_pkey"})
	if errors.Is(err, shderrors.ErrRulebookAlreadyExists) {
		t.Fatalf("unrelated unique violation was mapped as a duplicate name: %v", err)
	}
}
