package simulator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
)

// FleetDevice is one registered simulated device and its broker credentials.
type FleetDevice struct {
	DeviceID      string `json:"deviceId"`
	Serial        string `json:"serial"`
	Username      string `json:"username"`
	ClientID      string `json:"clientId"`
	Password      string `json:"password"`
	ReadingsTopic string `json:"readingsTopic"`
}

// Fleet is the content of the fleet file.
type Fleet struct {
	OrgSlug string        `json:"orgSlug"`
	Devices []FleetDevice `json:"devices"`
}

// ReadFleet loads and checks a fleet file.
func ReadFleet(path string) (Fleet, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // path chosen by the developer running the simulator
	if err != nil {
		return Fleet{}, fmt.Errorf("read fleet file: %w", err)
	}
	var f Fleet
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Fleet{}, fmt.Errorf("fleet file %s: %w", path, err)
	}
	if len(f.Devices) == 0 {
		return Fleet{}, fmt.Errorf("fleet file %s: no devices", path)
	}
	for i, d := range f.Devices {
		if _, err := broker.ParseReadingsTopic(d.ReadingsTopic); err != nil || d.Username == "" || d.Password == "" {
			return Fleet{}, fmt.Errorf("fleet file %s: device %d is incomplete", path, i)
		}
	}
	return f, nil
}

// WriteFleet writes the fleet file with mode 0600; it holds passwords.
func WriteFleet(path string, f Fleet) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create fleet directory: %w", err)
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("write fleet file: %w", err)
	}
	return os.Rename(tmp, path)
}

// RegisterOptions say where and as whom to register simulated devices.
type RegisterOptions struct {
	APIURL, Email, Password, OrgSlug string
	Devices                          int
	SerialPrefix                     string
	Client                           *http.Client
}

// RegisterFleet signs in, registers Devices sensors named
// <SerialPrefix>-0001… through the API, and signs out. Devices registered
// before a failure are returned with the error so their credentials are
// not lost.
func RegisterFleet(ctx context.Context, o RegisterOptions) (Fleet, error) {
	c := o.Client
	if c == nil {
		jar, _ := cookiejar.New(nil)
		c = &http.Client{Jar: jar, Timeout: 30 * time.Second}
	}
	base := strings.TrimRight(o.APIURL, "/")

	var login struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := call(ctx, c, http.MethodPost, base+"/api/v1/auth/login", "", map[string]string{"email": o.Email, "password": o.Password}, http.StatusOK, &login); err != nil {
		return Fleet{}, fmt.Errorf("sign in: %w", err)
	}
	defer func() {
		_ = call(context.WithoutCancel(ctx), c, http.MethodPost, base+"/api/v1/auth/logout", login.CSRFToken, nil, http.StatusNoContent, nil)
	}()

	fleet := Fleet{OrgSlug: o.OrgSlug}
	due := time.Now().UTC().AddDate(0, 6, 0).Format(time.DateOnly)
	for i := 1; i <= o.Devices; i++ {
		serial := fmt.Sprintf("%s-%04d", o.SerialPrefix, i)
		var reg struct {
			Device struct {
				ID string `json:"id"`
			} `json:"device"`
			Credentials struct {
				Username string   `json:"username"`
				ClientID string   `json:"clientId"`
				Password string   `json:"password"`
				Topics   []string `json:"topics"`
			} `json:"credentials"`
		}
		body := map[string]string{"serial": serial, "kind": "sensor", "displayName": "Simulated sensor " + serial, "calibrationDueOn": due}
		if err := call(ctx, c, http.MethodPost, base+"/api/v1/orgs/"+o.OrgSlug+"/devices", login.CSRFToken, body, http.StatusCreated, &reg); err != nil {
			return fleet, fmt.Errorf("register %s: %w", serial, err)
		}
		d := FleetDevice{
			DeviceID: reg.Device.ID, Serial: serial, Username: reg.Credentials.Username,
			ClientID: reg.Credentials.ClientID, Password: reg.Credentials.Password,
		}
		for _, t := range reg.Credentials.Topics {
			if _, err := broker.ParseReadingsTopic(t); err == nil {
				d.ReadingsTopic = t
			}
		}
		if d.ReadingsTopic == "" {
			return fleet, fmt.Errorf("register %s: no readings topic in the response", serial)
		}
		fleet.Devices = append(fleet.Devices, d)
	}
	return fleet, nil
}

func call(ctx context.Context, c *http.Client, method, url, csrf string, in any, want int, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != want {
		var e struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &e)
		return fmt.Errorf("%s %s: status %d %s", method, req.URL.Path, resp.StatusCode, e.Code)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("unexpected response body")
		}
	}
	return nil
}
