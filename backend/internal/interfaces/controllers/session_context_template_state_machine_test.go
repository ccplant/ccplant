package controllers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
)

type contextTemplateStateRepo struct {
	templates []*entities.SessionContextTemplate
	updateErr error
}

func (r *contextTemplateStateRepo) Create(context.Context, *entities.SessionContextTemplate) error {
	return nil
}
func (r *contextTemplateStateRepo) Get(_ context.Context, id string) (*entities.SessionContextTemplate, error) {
	for _, item := range r.templates {
		if item.ID == id {
			return item, nil
		}
	}
	return nil, nil
}
func (r *contextTemplateStateRepo) List(context.Context, repositories.SessionContextTemplateFilter) ([]*entities.SessionContextTemplate, error) {
	return r.templates, nil
}
func (r *contextTemplateStateRepo) Update(_ context.Context, item *entities.SessionContextTemplate) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	return nil
}
func (r *contextTemplateStateRepo) Delete(context.Context, string) error { return nil }

type contextTemplateRouteRepo struct {
	saved   *repositories.SessionRoute
	saveErr error
}

func (r *contextTemplateRouteRepo) Save(_ context.Context, route *repositories.SessionRoute) error {
	if r.saveErr != nil {
		return r.saveErr
	}
	copy := *route
	r.saved = &copy
	return nil
}
func (*contextTemplateRouteRepo) Get(context.Context, string) (*repositories.SessionRoute, error) {
	return nil, nil
}
func (*contextTemplateRouteRepo) List(context.Context, string) ([]*repositories.SessionRoute, error) {
	return nil, nil
}
func (*contextTemplateRouteRepo) Delete(context.Context, string) error { return nil }

func TestRecoverPendingContextTemplatePublishesRouteBeforeReady(t *testing.T) {
	template := &entities.SessionContextTemplate{ID: "tpl_one", SourceSessionID: "session-one", Status: entities.SessionContextTemplatePreparing}
	templates := &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{template}}
	routes := &contextTemplateRouteRepo{}
	controller := &SessionController{contextTemplateRepo: templates, sessionRouteRepo: routes}
	route := &repositories.SessionRoute{SessionID: "session-one", UserID: "alice", Status: "active", StatusUpdatedAt: time.Now().Add(-time.Minute)}

	recovered, err := controller.recoverPendingContextTemplate(context.Background(), "session-one", route)
	if err != nil {
		t.Fatal(err)
	}
	if recovered == nil || recovered.Status != entities.SessionContextTemplateReady {
		t.Fatalf("recovered=%+v", recovered)
	}
	if routes.saved == nil || routes.saved.Status != "templated" || routes.saved.ContextTemplateID != template.ID {
		t.Fatalf("saved route=%+v", routes.saved)
	}
}

func TestRecoverPendingContextTemplateKeepsPreparingWhenRouteSaveFails(t *testing.T) {
	template := &entities.SessionContextTemplate{ID: "tpl_one", SourceSessionID: "session-one", Status: entities.SessionContextTemplatePreparing}
	controller := &SessionController{
		contextTemplateRepo: &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{template}},
		sessionRouteRepo:    &contextTemplateRouteRepo{saveErr: errors.New("conflict")},
	}
	recovered, err := controller.recoverPendingContextTemplate(context.Background(), "session-one", &repositories.SessionRoute{SessionID: "session-one", UserID: "alice"})
	if err == nil || recovered != nil {
		t.Fatalf("recovered=%+v err=%v", recovered, err)
	}
	if template.Status != entities.SessionContextTemplatePreparing {
		t.Fatalf("status=%q", template.Status)
	}
}

func TestRecoverPendingContextTemplateRejectsAmbiguousReservation(t *testing.T) {
	repo := &contextTemplateStateRepo{templates: []*entities.SessionContextTemplate{
		{ID: "tpl_one", SourceSessionID: "session-one", Status: entities.SessionContextTemplatePreparing},
		{ID: "tpl_two", SourceSessionID: "session-one", Status: entities.SessionContextTemplatePreparing},
	}}
	controller := &SessionController{contextTemplateRepo: repo, sessionRouteRepo: &contextTemplateRouteRepo{}}
	if recovered, err := controller.recoverPendingContextTemplate(context.Background(), "session-one", &repositories.SessionRoute{SessionID: "session-one", UserID: "alice"}); err == nil || recovered != nil {
		t.Fatalf("recovered=%+v err=%v", recovered, err)
	}
}
