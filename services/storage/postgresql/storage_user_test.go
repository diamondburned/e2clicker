package postgresql

import (
	"context"
	"errors"
	"testing"
	"time"

	e2clickermodule "e2clicker.app/nix/modules/e2clicker"
	"e2clicker.app/services/dosage"
	"e2clicker.app/services/user"
	"github.com/alecthomas/assert/v2"
	"github.com/neilotoole/slogt"
	"go.uber.org/fx/fxtest"
)

func TestUserAndSessionUnknownUser(t *testing.T) {
	ctx := context.Background()
	uri := startTestPostgres(t)

	lc := fxtest.NewLifecycle(t)
	s, err := NewStorage(lc, e2clickermodule.PostgreSQL{DatabaseURI: uri}, slogt.New(t))
	assert.NoError(t, err)
	lc.RequireStart()
	defer lc.RequireStop()

	users := s.userStorage()
	sessions := s.userSessionStorage()

	const missingSecret user.Secret = "NONEXISTENTUSER1"

	_, err = users.User(ctx, missingSecret)
	assert.True(t, errors.Is(err, user.ErrUnknownUser))

	err = sessions.RegisterSession(ctx, []byte("token-1"), missingSecret, "test-agent")
	assert.True(t, errors.Is(err, user.ErrUnknownUser))

	const validSecret user.Secret = "EXISTENTUSER0001"
	_, err = users.CreateUser(ctx, validSecret, "Alice")
	assert.NoError(t, err)

	err = sessions.RegisterSession(ctx, []byte("token-2"), validSecret, "test-agent")
	assert.NoError(t, err)
}

func TestDeleteUserHardCascade(t *testing.T) {
	ctx := context.Background()
	uri := startTestPostgres(t)

	lc := fxtest.NewLifecycle(t)
	s, err := NewStorage(lc, e2clickermodule.PostgreSQL{DatabaseURI: uri}, slogt.New(t))
	assert.NoError(t, err)
	lc.RequireStart()
	defer lc.RequireStop()

	users := s.userStorage()
	sessions := s.userSessionStorage()
	dosageStore := s.dosageStorage()
	historyStore := s.doseHistoryStorage()

	const secret user.Secret = "DELETEUSER000001"
	err = users.DeleteUser(ctx, secret)
	assert.True(t, errors.Is(err, user.ErrUnknownUser))

	_, err = users.CreateUser(ctx, secret, "DeleteMe")
	assert.NoError(t, err)

	err = sessions.RegisterSession(ctx, []byte("delete-token-1"), secret, "test-agent")
	assert.NoError(t, err)

	err = dosageStore.SetDosage(ctx, secret, dosage.Dosage{
		DeliveryMethod: "EV im",
		Dose:           4,
		Interval:       7,
	})
	assert.NoError(t, err)

	_, err = historyStore.RecordDose(ctx, secret, dosage.Dose{
		DeliveryMethod: "EV im",
		Dose:           4,
		TakenAt:        time.Now().Add(-24 * time.Hour).Truncate(time.Second),
		Comment:        "to be deleted",
	})
	assert.NoError(t, err)

	assert.NoError(t, users.DeleteUser(ctx, secret))

	_, err = users.User(ctx, secret)
	assert.True(t, errors.Is(err, user.ErrUnknownUser))

	_, err = sessions.ValidateSession(ctx, []byte("delete-token-1"))
	assert.True(t, errors.Is(err, user.ErrInvalidSession))

	sched, err := dosageStore.Dosage(ctx, secret)
	assert.NoError(t, err)
	assert.Zero(t, sched)

	doses, err := historyStore.DoseHistory(ctx, secret, time.Time{}, time.Now().Add(time.Hour))
	assert.NoError(t, err)
	assert.Equal(t, len(doses), 0)

	// Re-deleting must report ErrUnknownUser since the row is gone (hard delete).
	err = users.DeleteUser(ctx, secret)
	assert.True(t, errors.Is(err, user.ErrUnknownUser))
}
