package ingest

import (
	"bytes"
	"encoding/json"
	"slices"
)

// CodeDuplicateField refuses an object that names the same field twice.
const CodeDuplicateField = "duplicate_field"

// Field names allowed in a device payload and in a backfill item.
var (
	payloadKeys      = []string{"seq", "measuredAt", "tempCMilli", "doorOpen", "batteryPct"}
	backfillItemKeys = append([]string{"deviceId"}, payloadKeys...)
	backfillBodyKeys = []string{"readings"}
)

// maxReportedKey bounds a field name echoed in a PayloadError. Field names
// come from devices and end up in logs and API answers.
const maxReportedKey = 32

// checkKeys reads the top-level keys of a JSON object and refuses the
// object unless every key is one of allowed, spelled exactly, and appears
// once. encoding/json alone would match "SEQ" to seq and keep the last of
// two "seq" fields, so a payload could mean one thing to ColdTrace and
// another to a gateway, a proxy or an auditor reading the same bytes.
// Values are only skipped here; the struct decode checks them.
func checkKeys(body []byte, allowed []string) *PayloadError {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return &PayloadError{Code: CodeMalformed}
	}
	seen := make([]string, 0, len(allowed))
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return &PayloadError{Code: CodeMalformed}
		}
		key, _ := tok.(string)
		if !slices.Contains(allowed, key) {
			return &PayloadError{Code: CodeMalformed, Field: reportedKey(key)}
		}
		if slices.Contains(seen, key) {
			return &PayloadError{Code: CodeDuplicateField, Field: key}
		}
		seen = append(seen, key)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return &PayloadError{Code: CodeMalformed}
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return &PayloadError{Code: CodeMalformed}
	}
	return nil
}

// reportedKey returns an unknown key when it is short printable ASCII,
// else "" so that nothing a device chose to send reaches a log line.
func reportedKey(key string) string {
	if key == "" || len(key) > maxReportedKey {
		return ""
	}
	for _, c := range []byte(key) {
		if c < 0x21 || c > 0x7e {
			return ""
		}
	}
	return key
}
