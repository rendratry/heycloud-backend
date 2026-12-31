package service

import (
	"context"
	"slices"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// Admins manages staff accounts. Superadmins are out of its reach.
type Admins struct {
	Store *repository.Store
}

type AdminInput struct {
	Name  string `json:"name" validate:"required,min=2,max=120"`
	Email string `json:"email" validate:"required,email,max=190"`
	// Password may stay empty on an update, which keeps the current one.
	Password    string   `json:"password" validate:"omitempty,min=12,max=72"`
	Permissions []string `json:"permissions" validate:"required,min=1,unique"`
	IsActive    *bool    `json:"is_active" validate:"required"`
}

// Save creates an admin when id is 0. Changes apply to the admin's next request,
// and a new password ends their open sessions.
func (s *Admins) Save(ctx context.Context, id int64, in AdminInput) (repository.AdminRow, error) {
	u := repository.AdminRow{User: domain.User{Role: domain.RoleAdmin}}
	if id != 0 {
		var err error
		if u, err = s.Get(ctx, id); err != nil {
			return u, err
		}
	}
	for _, p := range in.Permissions {
		if !slices.Contains(domain.Features, p) {
			return u, domain.E(domain.KindInvalid, "invalid_permission", "%q is not a feature", p)
		}
	}
	if id == 0 && in.Password == "" {
		return u, domain.E(domain.KindInvalid, "password_required", "a new admin needs a password")
	}
	if in.Password != "" {
		hash, err := hashPassword(in.Password)
		if err != nil {
			return u, err
		}
		u.PasswordHash = hash
	}
	u.Name, u.Email, u.Permissions, u.IsActive = cleanName(in.Name), normalizeEmail(in.Email), in.Permissions, *in.IsActive
	var err error
	if id == 0 {
		err = s.Store.CreateUser(ctx, &u.User)
	} else {
		err = s.Store.UpdateAdmin(ctx, &u.User)
	}
	if repository.IsDuplicate(err) {
		return u, domain.E(domain.KindConflict, "email_taken", "email is already registered")
	}
	if err != nil {
		return u, err
	}
	return s.Get(ctx, u.ID)
}

func (s *Admins) Get(ctx context.Context, id int64) (repository.AdminRow, error) {
	u, err := s.Store.AdminByID(ctx, id)
	return u, orNotFound(err, "admin")
}

func (s *Admins) Delete(ctx context.Context, id int64) error {
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	err := s.Store.DeleteAdmin(ctx, id)
	if repository.IsReferenced(err) {
		return domain.E(domain.KindConflict, "admin_in_use", "other records name this admin, deactivate it instead")
	}
	return err
}
