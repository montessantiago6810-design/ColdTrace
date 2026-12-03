package api

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// DeviceJSON is a device in API responses.
type DeviceJSON struct {
	ID               uuid.UUID  `json:"id"`
	Serial           string     `json:"serial"`
	Kind             string     `json:"kind"`
	DisplayName      string     `json:"displayName"`
	CalibrationDueOn string     `json:"calibrationDueOn"`
	Calibration      string     `json:"calibration"`
	Status           string     `json:"status"`
	CreatedAt        time.Time  `json:"createdAt"`
	RevokedAt        *time.Time `json:"revokedAt,omitempty"`
}

// CredentialsJSON is returned once by POST /devices.
type CredentialsJSON struct {
	Username string   `json:"username"`
	ClientID string   `json:"clientId"`
	Password string   `json:"password"`
	Topics   []string `json:"topics"`
}

// RegisteredJSON is the body of a successful registration.
type RegisteredJSON struct {
	Device      DeviceJSON      `json:"device"`
	Credentials CredentialsJSON `json:"credentials"`
}

type registerRequest struct {
	Serial           string `json:"serial"`
	Kind             string `json:"kind"`
	DisplayName      string `json:"displayName"`
	CalibrationDueOn string `json:"calibrationDueOn"`
}

type deviceHandlers struct {
	svc    *devices.Service
	logger *slog.Logger
}

func (h *deviceHandlers) toJSON(d devices.Device) DeviceJSON {
	return DeviceJSON{
		ID: d.ID, Serial: d.Serial, Kind: string(d.Kind), DisplayName: d.DisplayName,
		CalibrationDueOn: d.CalibrationDueOn.Format(time.DateOnly),
		Calibration:      devices.CalibrationState(d.CalibrationDueOn, h.svc.Today()),
		Status:           string(d.Status), CreatedAt: d.CreatedAt, RevokedAt: d.RevokedAt,
	}
}

func (h *deviceHandlers) list(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	list, err := h.svc.List(r.Context(), mem.OrgID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]DeviceJSON, len(list))
	for i, d := range list {
		out[i] = h.toJSON(d)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"devices": out})
}

func (h *deviceHandlers) get(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := deviceID(w, r)
	if !ok {
		return
	}
	d, err := h.svc.Get(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, h.toJSON(d))
}

func (h *deviceHandlers) register(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	var req registerRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	d, creds, err := h.svc.Register(r.Context(), mem.OrgID, p.UserID, devices.NewDevice(req))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logger.InfoContext(r.Context(), "device registered",
		slog.String("org_id", mem.OrgID.String()), slog.String("device_id", d.ID.String()), slog.String("by", p.UserID.String()))
	w.Header().Set("Location", r.URL.Path+"/"+d.ID.String())
	httpx.WriteJSON(w, http.StatusCreated, RegisteredJSON{
		Device: h.toJSON(d),
		Credentials: CredentialsJSON{
			Username: creds.Username, ClientID: creds.ClientID, Password: creds.Password, Topics: creds.Topics,
		},
	})
}

func (h *deviceHandlers) revoke(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	id, ok := deviceID(w, r)
	if !ok {
		return
	}
	d, err := h.svc.Revoke(r.Context(), mem.OrgID, id, p.UserID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logger.InfoContext(r.Context(), "device revoked",
		slog.String("org_id", mem.OrgID.String()), slog.String("device_id", d.ID.String()), slog.String("by", p.UserID.String()))
	httpx.WriteJSON(w, http.StatusOK, h.toJSON(d))
}

func deviceID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		// Same answer as an unknown device.
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "device not found")
		return uuid.UUID{}, false
	}
	return id, true
}

func (h *deviceHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var verr *devices.ValidationError
	switch {
	case errors.As(err, &verr):
		httpx.WriteValidation(w, r, verr.Fields)
	case errors.Is(err, devices.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "device not found")
	case errors.Is(err, devices.ErrDuplicate):
		httpx.WriteError(w, r, http.StatusConflict, "serial_taken", "a device with this serial is already registered")
	case errors.Is(err, devices.ErrAlreadyRevoked):
		httpx.WriteError(w, r, http.StatusConflict, "already_revoked", "the device is already revoked")
	case errors.Is(err, devices.ErrBroker):
		h.logger.ErrorContext(r.Context(), "broker provisioning", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "broker_unavailable", "the MQTT broker did not apply the change; nothing was saved")
	default:
		h.logger.ErrorContext(r.Context(), "device request", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "device request failed")
	}
}
