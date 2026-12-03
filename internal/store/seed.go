package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// DemoOrg is an organization created by SeedDemo.
type DemoOrg struct {
	Slug, Name string
}

// DemoUser is a fictional demo account and its roles per organization slug.
type DemoUser struct {
	Email, DisplayName string
	Roles              map[string][]auth.Role
}

// DemoOrgs and DemoUsers are the fictional accounts used for local demos
// and role-matrix checks: one persona per role in nordic-pharma, plus a
// device admin in fresh-fleet for cross-organization checks.
var (
	DemoOrgs = []DemoOrg{
		{Slug: "nordic-pharma", Name: "Nordic Pharma Logistics (demo)"},
		{Slug: "fresh-fleet", Name: "Fresh Fleet Foods (demo)"},
	}
	DemoUsers = []DemoUser{
		{Email: "dana@nordic-pharma.example", DisplayName: "Dana Dispatcher", Roles: map[string][]auth.Role{"nordic-pharma": {auth.RoleDispatcher}}},
		{Email: "quinn@nordic-pharma.example", DisplayName: "Quinn Quality", Roles: map[string][]auth.Role{"nordic-pharma": {auth.RoleQualityReviewer}}},
		{Email: "sam@nordic-pharma.example", DisplayName: "Sam Site", Roles: map[string][]auth.Role{"nordic-pharma": {auth.RoleSiteManager}}},
		{Email: "ari@nordic-pharma.example", DisplayName: "Ari Auditor", Roles: map[string][]auth.Role{"nordic-pharma": {auth.RoleAuditor}}},
		{Email: "devi@nordic-pharma.example", DisplayName: "Devi Devices", Roles: map[string][]auth.Role{"nordic-pharma": {auth.RoleDeviceAdmin}}},
		{Email: "felix@fresh-fleet.example", DisplayName: "Felix Fleet", Roles: map[string][]auth.Role{"fresh-fleet": {auth.RoleDeviceAdmin, auth.RoleDispatcher}}},
	}
)

// SeedDemo creates or updates the demo organizations and accounts, all
// with password, in one transaction. Running it again resets the
// passwords and roles and changes nothing else.
func SeedDemo(ctx context.Context, pool *pgxpool.Pool, password string, params auth.PasswordParams) error {
	if err := auth.ValidatePassword(password); err != nil {
		return err
	}
	hash, err := auth.HashPassword(password, params)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(pool).WithTx(tx)
		orgIDs := map[string]db.Organization{}
		for _, o := range DemoOrgs {
			org, err := q.GetOrganizationBySlug(ctx, o.Slug)
			if errors.Is(err, pgx.ErrNoRows) {
				org, err = q.CreateOrganization(ctx, db.CreateOrganizationParams{Slug: o.Slug, Name: o.Name})
			}
			if err != nil {
				return fmt.Errorf("organization %s: %w", o.Slug, err)
			}
			orgIDs[o.Slug] = org
		}
		for _, u := range DemoUsers {
			user, err := q.GetUserByEmail(ctx, u.Email)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				user, err = q.CreateUser(ctx, db.CreateUserParams{Email: u.Email, DisplayName: u.DisplayName, PasswordHash: hash})
			case err == nil:
				err = q.SetUserPassword(ctx, db.SetUserPasswordParams{ID: user.ID, PasswordHash: hash})
			}
			if err != nil {
				return fmt.Errorf("user %s: %w", u.Email, err)
			}
			for slug, roles := range u.Roles {
				raw := make([]string, len(roles))
				for i, r := range roles {
					raw[i] = string(r)
				}
				if _, err := q.UpsertMembership(ctx, db.UpsertMembershipParams{OrgID: orgIDs[slug].ID, UserID: user.ID, Roles: raw}); err != nil {
					return fmt.Errorf("membership %s in %s: %w", u.Email, slug, err)
				}
			}
		}
		return nil
	})
}
