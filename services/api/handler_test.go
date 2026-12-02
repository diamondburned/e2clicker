package api

import (
	"cmp"
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"e2clicker.app/internal/ptr"
	"e2clicker.app/services/api/openapi"
	"e2clicker.app/services/dosage"
	dosageapi "e2clicker.app/services/dosage/openapi"
	"e2clicker.app/services/notification"
	notificationapi "e2clicker.app/services/notification/openapi"
	"e2clicker.app/services/user"
	"github.com/alecthomas/assert/v2"
	"github.com/neilotoole/slogt"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"go.uber.org/fx/fxtest"
	"libdb.so/ctxt"
)

type stubUserNotificationService struct {
	notifyErr      error
	lastAttempt    *notificationapi.NotificationAttempt
	lastAttemptErr error
}

func (s *stubUserNotificationService) NotifyUser(ctx context.Context, secret user.Secret, t notificationapi.NotificationType) error {
	return s.notifyErr
}

func (s *stubUserNotificationService) UserPreferences(ctx context.Context, secret user.Secret) (notification.UserPreferences, error) {
	return notification.UserPreferences{}, nil
}

func (s *stubUserNotificationService) LastNotificationAttempt(ctx context.Context, secret user.Secret) (*notificationapi.NotificationAttempt, error) {
	return s.lastAttempt, s.lastAttemptErr
}

func (s *stubUserNotificationService) SetUserPreferences(ctx context.Context, secret user.Secret, preferences *notification.UserPreferences) error {
	return nil
}

func (s *stubUserNotificationService) SetUserPreferencesSafe(ctx context.Context, secret user.Secret, newPreferences, oldPreferences *notification.UserPreferences) error {
	return nil
}

func (s *stubUserNotificationService) SubscribeWebPush(ctx context.Context, secret user.Secret, subscription notificationapi.PushSubscription) error {
	return nil
}

func (s *stubUserNotificationService) UnsubscribeWebPush(ctx context.Context, secret user.Secret, deviceID string) error {
	return nil
}

func TestSendTestNotificationRateLimitAndErrors(t *testing.T) {
	notifs := &stubUserNotificationService{}
	lc := fxtest.NewLifecycle(t)
	h := newOpenAPIHandler(OpenAPIHandlerServices{
		UserNotifications: notifs,
	}, slogt.New(t), lc)

	ctx := ctxt.With(context.Background(), user.Session{UserSecret: "user-secret-1"})

	// ErrNoNotificationChannels must return public 400.
	notifs.notifyErr = notification.ErrNoNotificationChannels
	_, err := h.SendTestNotification(ctx, openapi.SendTestNotificationRequestObject{})
	assert.Error(t, err)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/notifications/test", nil).WithContext(ctx)
	writeError(rec, req, err, 0)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Upstream HTTPUnknownStatusError must not leak response body and must return 500.
	notifs.notifyErr = notification.HTTPUnknownStatusError{
		StatusCode: 502,
		Body:       "internal-secret-backend-body",
	}
	_, err = h.SendTestNotification(ctx, openapi.SendTestNotificationRequestObject{})
	assert.Error(t, err)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/notifications/test", nil).WithContext(ctx)
	writeError(rec, req, err, 0)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.False(t, strings.Contains(rec.Body.String(), "internal-secret-backend-body"))

	// Burst of 3 succeeds (2 tokens spent above -> 3rd succeeds, 4th fails with 429).
	notifs.notifyErr = nil
	_, err = h.SendTestNotification(ctx, openapi.SendTestNotificationRequestObject{})
	assert.NoError(t, err)

	_, err = h.SendTestNotification(ctx, openapi.SendTestNotificationRequestObject{})
	assert.Error(t, err)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/notifications/test", nil).WithContext(ctx)
	writeError(rec, req, err, 0)
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.NotEqual(t, "", rec.Header().Get("Retry-After"))
}

func TestUserNotificationStatus(t *testing.T) {
	notifs := &stubUserNotificationService{}
	lc := fxtest.NewLifecycle(t)
	h := newOpenAPIHandler(OpenAPIHandlerServices{
		UserNotifications: notifs,
	}, slogt.New(t), lc)

	ctx := ctxt.With(context.Background(), user.Session{UserSecret: "user-secret-1"})

	resp, err := h.UserNotificationStatus(ctx, openapi.UserNotificationStatusRequestObject{})
	assert.NoError(t, err)
	statusResp, ok := resp.(openapi.UserNotificationStatus200JSONResponse)
	assert.True(t, ok)
	assert.Equal(t, (*openapi.NotificationAttempt)(nil), statusResp.LastAttempt)

	sentAt := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	notifs.lastAttempt = &notificationapi.NotificationAttempt{
		SentAt:      sentAt,
		Errored:     true,
		ErrorReason: ptr.To("webPush: subscription expired"),
	}

	resp, err = h.UserNotificationStatus(ctx, openapi.UserNotificationStatusRequestObject{})
	assert.NoError(t, err)
	statusResp, ok = resp.(openapi.UserNotificationStatus200JSONResponse)
	assert.True(t, ok)
	assert.True(t, statusResp.LastAttempt != nil)
	assert.Equal(t, sentAt, statusResp.LastAttempt.SentAt)
	assert.True(t, statusResp.LastAttempt.Errored)
	assert.Equal(t, ptr.To("webPush: subscription expired"), statusResp.LastAttempt.ErrorReason)
}

type stubUserStorage struct{}

func (stubUserStorage) CreateUser(context.Context, user.Secret, string) (user.User, error) {
	return user.User{}, nil
}

func (stubUserStorage) User(context.Context, user.Secret) (user.User, error) {
	return user.User{}, user.ErrUnknownUser
}

func (stubUserStorage) UpdateUserName(context.Context, user.Secret, string) error {
	return nil
}

func (stubUserStorage) UpdateUserLocale(context.Context, user.Secret, user.Locale) error {
	return nil
}

func (stubUserStorage) DeleteUser(context.Context, user.Secret) error {
	return nil
}

type stubUserSessionStorage struct {
	registerErr error
}

func (s stubUserSessionStorage) RegisterSession(context.Context, []byte, user.Secret, string) error {
	return s.registerErr
}

func (stubUserSessionStorage) ValidateSession(context.Context, []byte) (user.Session, error) {
	return user.Session{}, user.ErrInvalidSession
}

func (stubUserSessionStorage) ListSessions(context.Context, user.Secret) ([]user.Session, error) {
	return nil, nil
}

func (stubUserSessionStorage) DeleteSession(context.Context, user.Secret, int64) error {
	return nil
}

func TestAuthUnknownUser(t *testing.T) {
	users, err := user.NewUserService(user.UserServiceConfig{
		UserStorage:        stubUserStorage{},
		UserSessionStorage: stubUserSessionStorage{registerErr: user.ErrUnknownUser},
	})
	assert.NoError(t, err)

	lc := fxtest.NewLifecycle(t)
	h := newOpenAPIHandler(OpenAPIHandlerServices{
		Users: users,
	}, slogt.New(t), lc)

	ctx := context.Background()
	_, err = h.Auth(ctx, openapi.AuthRequestObject{
		Body: &openapi.AuthJSONRequestBody{Secret: "NONEXISTENTUSER1"},
	})
	assert.Error(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth", nil).WithContext(ctx)
	writeError(rec, req, err, 0)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	var body openapi.Error
	assert.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "unknown user", body.Message)
	assert.Equal(t, (*bool)(nil), body.Internal)
}

type stubDosageStorage struct {
	methods []dosage.DeliveryMethod
	dosage  *dosage.Dosage
}

func (s *stubDosageStorage) DeliveryMethods(context.Context) ([]dosage.DeliveryMethod, error) {
	return s.methods, nil
}

func (s *stubDosageStorage) Dosage(context.Context, user.Secret) (*dosage.Dosage, error) {
	return s.dosage, nil
}

func (s *stubDosageStorage) SetDosage(_ context.Context, _ user.Secret, d dosage.Dosage) error {
	s.dosage = &d
	return nil
}

func (s *stubDosageStorage) ClearDosage(context.Context, user.Secret) error {
	s.dosage = nil
	return nil
}

type stubDoseHistoryStorage struct {
	recorded []dosage.Dose
	edited   []dosage.Dose
}

func (s *stubDoseHistoryStorage) RecordDose(_ context.Context, _ user.Secret, dose dosage.Dose) (dosage.Dose, error) {
	dose.ID = uuid.NewV7()
	s.recorded = append(s.recorded, dose)
	return dose, nil
}

func (s *stubDoseHistoryStorage) ImportDoses(context.Context, user.Secret, iter.Seq[dosage.Dose]) (int64, error) {
	return 0, nil
}

func (s *stubDoseHistoryStorage) EditDose(_ context.Context, _ user.Secret, id uuid.UUID, dose dosage.Dose) error {
	dose.ID = id
	s.edited = append(s.edited, dose)
	return nil
}

func (s *stubDoseHistoryStorage) ForgetDoses(context.Context, user.Secret, []uuid.UUID) error {
	return nil
}

func (s *stubDoseHistoryStorage) DoseHistory(context.Context, user.Secret, time.Time, time.Time) ([]dosage.Dose, error) {
	return s.recorded, nil
}

func (s *stubDoseHistoryStorage) DoseHistoryPage(_ context.Context, _ user.Secret, opts dosage.DoseHistoryPageOptions) (dosage.DoseHistoryPageResult, error) {
	sorted := slices.Clone(s.recorded)
	slices.SortFunc(sorted, func(a, b dosage.Dose) int {
		if c := b.TakenAt.Compare(a.TakenAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID.String(), a.ID.String())
	})

	filtered := make([]dosage.Dose, 0, len(sorted))
	for _, d := range sorted {
		if opts.Start != nil && d.TakenAt.Before(*opts.Start) {
			continue
		}
		if opts.End != nil && !d.TakenAt.Before(*opts.End) {
			continue
		}
		if opts.Before != nil {
			takenCmp := d.TakenAt.Compare(opts.Before.TakenAt)
			if takenCmp > 0 || (takenCmp == 0 && cmp.Compare(d.ID.String(), opts.Before.ID.String()) >= 0) {
				continue
			}
		}
		filtered = append(filtered, d)
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}

	hasMore := len(filtered) > limit
	if hasMore {
		filtered = filtered[:limit]
	}

	var nextCursor *dosage.DoseHistoryCursor
	if hasMore && len(filtered) > 0 {
		last := filtered[len(filtered)-1]
		nextCursor = &dosage.DoseHistoryCursor{TakenAt: last.TakenAt, ID: last.ID}
	}

	return dosage.DoseHistoryPageResult{
		Doses:      filtered,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}, nil
}

func TestRecordAndEditDoseValidation(t *testing.T) {
	dosageStore := &stubDosageStorage{
		methods: []dosage.DeliveryMethod{
			{ID: "EV im", Units: "mg", Name: "Estradiol Valerate (IM)"},
			{ID: "patch tw", Units: "mcg/day", Name: "Twice-Weekly Patch"},
		},
	}
	historyStore := &stubDoseHistoryStorage{}
	lc := fxtest.NewLifecycle(t)
	h := newOpenAPIHandler(OpenAPIHandlerServices{
		Dosage:      dosageStore,
		DoseHistory: historyStore,
	}, slogt.New(t), lc)

	ctx := ctxt.With(context.Background(), user.Session{UserSecret: "user-secret-1"})

	assertStatus := func(err error, wantCode int) {
		t.Helper()
		assert.Error(t, err)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/dosage/dose", nil).WithContext(ctx)
		writeError(rec, req, err, 0)
		assert.Equal(t, wantCode, rec.Code)
	}

	// Omitting deliveryMethod/dose without a schedule must fail with 400.
	_, err := h.RecordDose(ctx, openapi.RecordDoseRequestObject{
		Body: &openapi.RecordDoseJSONRequestBody{},
	})
	assertStatus(err, http.StatusBadRequest)

	// Custom dose without a schedule must succeed when both deliveryMethod & dose are provided.
	takenAt := time.Date(2025, 1, 10, 12, 0, 0, 0, time.UTC)
	takenOffAt := takenAt.Add(84 * time.Hour)
	resp, err := h.RecordDose(ctx, openapi.RecordDoseRequestObject{
		Body: &openapi.RecordDoseJSONRequestBody{
			DeliveryMethod: ptr.To("patch tw"),
			Dose:           ptr.To(float32(100)),
			TakenAt:        &takenAt,
			TakenOffAt:     &takenOffAt,
			Comment:        ptr.To("custom patch"),
		},
	})
	assert.NoError(t, err)
	recResp, ok := resp.(openapi.RecordDose200JSONResponse)
	assert.True(t, ok)
	assert.Equal(t, "patch tw", recResp.DeliveryMethod)
	assert.Equal(t, float32(100), recResp.Dose)
	assert.Equal(t, &takenOffAt, recResp.TakenOffAt)
	assert.Equal(t, ptr.To("custom patch"), recResp.Comment)

	// Configure a schedule and test override + validation failures.
	dosageStore.dosage = &dosageapi.Dosage{
		DeliveryMethod: "EV im",
		Dose:           5,
		Interval:       5,
	}

	// Default record uses schedule.
	resp, err = h.RecordDose(ctx, openapi.RecordDoseRequestObject{
		Body: &openapi.RecordDoseJSONRequestBody{},
	})
	assert.NoError(t, err)
	recResp = resp.(openapi.RecordDose200JSONResponse)
	assert.Equal(t, "EV im", recResp.DeliveryMethod)
	assert.Equal(t, float32(5), recResp.Dose)

	// Unknown delivery method -> 400.
	_, err = h.RecordDose(ctx, openapi.RecordDoseRequestObject{
		Body: &openapi.RecordDoseJSONRequestBody{
			DeliveryMethod: ptr.To("invalid"),
		},
	})
	assertStatus(err, http.StatusBadRequest)

	// Non-positive dose -> 400.
	_, err = h.RecordDose(ctx, openapi.RecordDoseRequestObject{
		Body: &openapi.RecordDoseJSONRequestBody{
			Dose: ptr.To(float32(0)),
		},
	})
	assertStatus(err, http.StatusBadRequest)

	// takenOffAt < takenAt -> 400.
	badOff := takenAt.Add(-time.Minute)
	_, err = h.RecordDose(ctx, openapi.RecordDoseRequestObject{
		Body: &openapi.RecordDoseJSONRequestBody{
			TakenAt:    &takenAt,
			TakenOffAt: &badOff,
		},
	})
	assertStatus(err, http.StatusBadRequest)

	// EditDose invalid method / dose / takenOffAt -> 400.
	_, err = h.EditDose(ctx, openapi.EditDoseRequestObject{
		DoseID: recResp.ID,
		Body: &openapi.EditDoseJSONRequestBody{
			DeliveryMethod: "invalid",
			Dose:           5,
			TakenAt:        takenAt,
		},
	})
	assertStatus(err, http.StatusBadRequest)

	_, err = h.EditDose(ctx, openapi.EditDoseRequestObject{
		DoseID: recResp.ID,
		Body: &openapi.EditDoseJSONRequestBody{
			DeliveryMethod: "EV im",
			Dose:           -1,
			TakenAt:        takenAt,
		},
	})
	assertStatus(err, http.StatusBadRequest)

	_, err = h.EditDose(ctx, openapi.EditDoseRequestObject{
		DoseID: recResp.ID,
		Body: &openapi.EditDoseJSONRequestBody{
			DeliveryMethod: "EV im",
			Dose:           5,
			TakenAt:        takenAt,
			TakenOffAt:     &badOff,
		},
	})
	assertStatus(err, http.StatusBadRequest)

	// SetDosage invalid interval -> 400.
	_, err = h.SetDosage(ctx, openapi.SetDosageRequestObject{
		Body: &openapi.SetDosageJSONRequestBody{
			DeliveryMethod: "EV im",
			Dose:           5,
			Interval:       0,
		},
	})
	assertStatus(err, http.StatusBadRequest)
}

func TestDosageHistoryPaginationValidation(t *testing.T) {
	historyStore := &stubDoseHistoryStorage{}
	t0 := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := range 5 {
		_, err := historyStore.RecordDose(context.Background(), "user-secret-1", dosage.Dose{
			DeliveryMethod: "EV im",
			Dose:           5,
			TakenAt:        t0.Add(time.Duration(i*180) * 24 * time.Hour),
		})
		assert.NoError(t, err)
	}

	lc := fxtest.NewLifecycle(t)
	h := newOpenAPIHandler(OpenAPIHandlerServices{
		DoseHistory: historyStore,
	}, slogt.New(t), lc)

	ctx := ctxt.With(context.Background(), user.Session{UserSecret: "user-secret-1"})

	// Mismatched cursor params -> 400.
	_, err := h.DosageHistory(ctx, openapi.DosageHistoryRequestObject{
		Params: openapi.DosageHistoryParams{
			BeforeTakenAt: &t0,
		},
	})
	assert.Error(t, err)

	badID := openapi_types.UUID(uuid.NewV7())
	_, err = h.DosageHistory(ctx, openapi.DosageHistoryRequestObject{
		Params: openapi.DosageHistoryParams{
			BeforeID: &badID,
		},
	})
	assert.Error(t, err)

	// end < start -> 400.
	after := t0.Add(time.Hour)
	_, err = h.DosageHistory(ctx, openapi.DosageHistoryRequestObject{
		Params: openapi.DosageHistoryParams{
			Start: &after,
			End:   &t0,
		},
	})
	assert.Error(t, err)

	// Multi-year pagination without 1-year cap.
	limit := 2
	p1Resp, err := h.DosageHistory(ctx, openapi.DosageHistoryRequestObject{
		Params: openapi.DosageHistoryParams{
			Limit: &limit,
		},
	})
	assert.NoError(t, err)
	p1 := p1Resp.(openapi.DosageHistory200JSONResponse)
	assert.Equal(t, 2, len(p1.Doses))
	assert.True(t, p1.HasMore)
	assert.NotZero(t, p1.NextCursor)

	p2Resp, err := h.DosageHistory(ctx, openapi.DosageHistoryRequestObject{
		Params: openapi.DosageHistoryParams{
			BeforeTakenAt: &p1.NextCursor.TakenAt,
			BeforeID:      &p1.NextCursor.ID,
			Limit:         &limit,
		},
	})
	assert.NoError(t, err)
	p2 := p2Resp.(openapi.DosageHistory200JSONResponse)
	assert.Equal(t, 2, len(p2.Doses))
	assert.True(t, p2.HasMore)

	p3Resp, err := h.DosageHistory(ctx, openapi.DosageHistoryRequestObject{
		Params: openapi.DosageHistoryParams{
			BeforeTakenAt: &p2.NextCursor.TakenAt,
			BeforeID:      &p2.NextCursor.ID,
			Limit:         &limit,
		},
	})
	assert.NoError(t, err)
	p3 := p3Resp.(openapi.DosageHistory200JSONResponse)
	assert.Equal(t, 1, len(p3.Doses))
	assert.False(t, p3.HasMore)
	assert.Zero(t, p3.NextCursor)
}
