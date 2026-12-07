// Package shipments holds product profiles (the temperature limits the
// rule engine applies) and shipments with their planned legs and
// lifecycle. Profiles are versioned; a shipment pins the profile version
// that was current when it was created.
package shipments

import (
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Limits are the rule inputs of one profile version. Temperatures are in
// milli-degrees Celsius and durations in whole minutes, like readings.
type Limits struct {
	MinCMilli        int32
	MaxCMilli        int32
	MaxExcursionMin  int32
	MaxCumulativeMin int32
	// MKTLimitCMilli is the mean kinetic temperature limit; nil disables
	// the MKT rule for the profile.
	MKTLimitCMilli *int32
	// ActivationEnergyJPerMol is ΔH for MKT.
	ActivationEnergyJPerMol int32
}

// Equal reports whether two limit sets are the same.
func (l Limits) Equal(o Limits) bool {
	if (l.MKTLimitCMilli == nil) != (o.MKTLimitCMilli == nil) {
		return false
	}
	if l.MKTLimitCMilli != nil && *l.MKTLimitCMilli != *o.MKTLimitCMilli {
		return false
	}
	return l.MinCMilli == o.MinCMilli && l.MaxCMilli == o.MaxCMilli &&
		l.MaxExcursionMin == o.MaxExcursionMin && l.MaxCumulativeMin == o.MaxCumulativeMin &&
		l.ActivationEnergyJPerMol == o.ActivationEnergyJPerMol
}

// Bounds of the limits; the database checks the same values.
const (
	MinTempCMilli = -100000
	MaxTempCMilli = 100000
	// MaxDurationMin is 30 days.
	MaxDurationMin = 43200
	// DefaultActivationEnergy is the common ΔH of 83.144 kJ/mol
	// (ΔH/R ≈ 10,000 K).
	DefaultActivationEnergy = 83144
	MinActivationEnergy     = 20000
	MaxActivationEnergy     = 300000
	MaxChangeNote           = 500
)

// Profile is a product profile with its latest limits.
type Profile struct {
	ID            uuid.UUID
	OrgID         uuid.UUID
	Code          string
	Name          string
	LatestVersion int32
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Latest        ProfileVersion
}

// ProfileVersion is one immutable set of limits.
type ProfileVersion struct {
	ProfileID  uuid.UUID
	Version    int32
	Limits     Limits
	ChangeNote string
	CreatedAt  time.Time
	CreatedBy  uuid.UUID
}

// ProfileDetail is a profile with every version, newest first.
type ProfileDetail struct {
	Profile  Profile
	Versions []ProfileVersion
}

// LimitsInput is the user input for a set of limits. Pointers tell a
// missing field from a zero value.
type LimitsInput struct {
	MinCMilli               *int32
	MaxCMilli               *int32
	MaxExcursionMin         *int32
	MaxCumulativeMin        *int32
	MKTLimitCMilli          *int32
	ActivationEnergyJPerMol *int32
}

// NewProfile is the input to Service.CreateProfile.
type NewProfile struct {
	Code   string
	Name   string
	Limits LimitsInput
	Note   string
}

// NewVersion is the input to Service.AddProfileVersion. BaseVersion is
// the version the editor started from; a different latest version means
// someone else changed the profile meanwhile.
type NewVersion struct {
	BaseVersion int32
	Limits      LimitsInput
	Note        string
}

// CreateProfileParams is what the store inserts as the profile and its
// version 1.
type CreateProfileParams struct {
	OrgID     uuid.UUID
	Code      string
	Name      string
	Limits    Limits
	Note      string
	CreatedBy uuid.UUID
}

// AddVersionParams is what the store appends.
type AddVersionParams struct {
	OrgID       uuid.UUID
	ProfileID   uuid.UUID
	BaseVersion int32
	Limits      Limits
	Note        string
	CreatedBy   uuid.UUID
}

var codeRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)

// validateLimits checks in and writes problems under prefix+field.
func validateLimits(in LimitsInput, fields map[string]string) Limits {
	var l Limits
	required := func(name string, v *int32) int32 {
		if v == nil {
			fields[name] = "required"
			return 0
		}
		return *v
	}
	l.MinCMilli = required("minCMilli", in.MinCMilli)
	l.MaxCMilli = required("maxCMilli", in.MaxCMilli)
	l.MaxExcursionMin = required("maxExcursionMin", in.MaxExcursionMin)
	l.MaxCumulativeMin = required("maxCumulativeMin", in.MaxCumulativeMin)

	inTemp := func(v int32) bool { return v >= MinTempCMilli && v <= MaxTempCMilli }
	if in.MinCMilli != nil && !inTemp(l.MinCMilli) {
		fields["minCMilli"] = "must be between -100000 and 100000 (milli-°C)"
	}
	if in.MaxCMilli != nil && !inTemp(l.MaxCMilli) {
		fields["maxCMilli"] = "must be between -100000 and 100000 (milli-°C)"
	}
	if in.MinCMilli != nil && in.MaxCMilli != nil && l.MinCMilli >= l.MaxCMilli && fields["maxCMilli"] == "" {
		fields["maxCMilli"] = "must be greater than minCMilli"
	}
	inDur := func(v int32) bool { return v >= 0 && v <= MaxDurationMin }
	if in.MaxExcursionMin != nil && !inDur(l.MaxExcursionMin) {
		fields["maxExcursionMin"] = "must be between 0 and 43200 minutes"
	}
	if in.MaxCumulativeMin != nil && !inDur(l.MaxCumulativeMin) {
		fields["maxCumulativeMin"] = "must be between 0 and 43200 minutes"
	}
	if in.MaxExcursionMin != nil && in.MaxCumulativeMin != nil && l.MaxExcursionMin > l.MaxCumulativeMin && fields["maxCumulativeMin"] == "" {
		fields["maxCumulativeMin"] = "must be at least maxExcursionMin"
	}
	if in.MKTLimitCMilli != nil {
		v := *in.MKTLimitCMilli
		l.MKTLimitCMilli = &v
		if v < l.MinCMilli || v > l.MaxCMilli {
			fields["mktLimitCMilli"] = "must lie within minCMilli and maxCMilli"
		}
	}
	l.ActivationEnergyJPerMol = DefaultActivationEnergy
	if in.ActivationEnergyJPerMol != nil {
		l.ActivationEnergyJPerMol = *in.ActivationEnergyJPerMol
		if l.ActivationEnergyJPerMol < MinActivationEnergy || l.ActivationEnergyJPerMol > MaxActivationEnergy {
			fields["activationEnergyJPerMol"] = "must be between 20000 and 300000 J/mol"
		}
	}
	return l
}

func validateNote(note string, fields map[string]string) string {
	note = strings.TrimSpace(note)
	if len([]rune(note)) > MaxChangeNote {
		fields["note"] = "at most 500 characters"
	}
	return note
}

func validateProfile(orgID, by uuid.UUID, in NewProfile) (CreateProfileParams, error) {
	fields := map[string]string{}
	p := CreateProfileParams{OrgID: orgID, CreatedBy: by}
	p.Code = strings.TrimSpace(in.Code)
	if !codeRe.MatchString(p.Code) {
		fields["code"] = "1–40 letters, digits, '.', '_' or '-', starting with a letter or digit"
	}
	p.Name = strings.TrimSpace(in.Name)
	if n := len([]rune(p.Name)); n < 1 || n > 120 {
		fields["name"] = "1–120 characters"
	}
	p.Limits = validateLimits(in.Limits, fields)
	p.Note = validateNote(in.Note, fields)
	if len(fields) > 0 {
		return CreateProfileParams{}, &ValidationError{Fields: fields}
	}
	return p, nil
}

func validateVersion(orgID, profileID, by uuid.UUID, in NewVersion) (AddVersionParams, error) {
	fields := map[string]string{}
	p := AddVersionParams{OrgID: orgID, ProfileID: profileID, CreatedBy: by, BaseVersion: in.BaseVersion}
	if in.BaseVersion < 1 {
		fields["baseVersion"] = "required: the version the change starts from"
	}
	p.Limits = validateLimits(in.Limits, fields)
	p.Note = validateNote(in.Note, fields)
	if p.Note == "" && fields["note"] == "" {
		fields["note"] = "say why the limits change"
	}
	if len(fields) > 0 {
		return AddVersionParams{}, &ValidationError{Fields: fields}
	}
	return p, nil
}
