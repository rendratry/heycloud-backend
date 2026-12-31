package service

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/sitepage"
)

// Templates manages the pages clients can choose from.
type Templates struct {
	Store *repository.Store
}

// DraftInput is the part of a template that decides how it looks.
type DraftInput struct {
	HTML       string                `json:"html" validate:"required,max=500000"`
	Fields     domain.TemplateFields `json:"fields" validate:"max=40,dive"`
	SampleName string                `json:"sample_name" validate:"required,max=120"`
	Sample     domain.Content        `json:"sample"`
}

type TemplateInput struct {
	DraftInput
	Name        string `json:"name" validate:"required,max=120"`
	Description string `json:"description" validate:"max=500"`
	IsActive    *bool  `json:"is_active" validate:"required"`
}

func (in DraftInput) template() (domain.SiteTemplate, error) {
	t := domain.SiteTemplate{HTML: in.HTML, Fields: in.Fields, SampleName: in.SampleName, Sample: in.Sample}
	return t, sitepage.Validate(&t)
}

// Preview renders an unsaved template.
func (s *Templates) Preview(in DraftInput) (string, error) {
	t, err := in.template()
	if err != nil {
		return "", err
	}
	return sitepage.Preview(t)
}

// Save creates a template when id is 0. Sites that already use it change the
// next time they are deployed.
func (s *Templates) Save(ctx context.Context, id int64, in TemplateInput) (domain.SiteTemplate, error) {
	t, err := in.template()
	if err != nil {
		return t, err
	}
	t.ID, t.Name, t.Description, t.IsActive = id, in.Name, in.Description, *in.IsActive
	if id == 0 {
		err = s.Store.CreateSiteTemplate(ctx, &t)
	} else {
		err = s.Store.UpdateSiteTemplate(ctx, &t)
	}
	if err != nil {
		return t, err
	}
	return s.Get(ctx, t.ID)
}

func (s *Templates) Get(ctx context.Context, id int64) (domain.SiteTemplate, error) {
	t, err := s.Store.SiteTemplateByID(ctx, id)
	return t, orNotFound(err, "template")
}

func (s *Templates) Delete(ctx context.Context, id int64) error {
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	err := s.Store.DeleteSiteTemplate(ctx, id)
	if repository.IsReferenced(err) {
		return domain.E(domain.KindConflict, "template_in_use", "sites still use this template, deactivate it instead")
	}
	return err
}
