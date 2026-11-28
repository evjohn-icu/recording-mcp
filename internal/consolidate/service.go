package consolidate

import (
	"context"
	"database/sql"
	"time"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
)

type Service struct {
	Store *memory.Store
	DB    *sql.DB
}

func New(store *memory.Store, db *sql.DB) *Service                     { return &Service{Store: store, DB: db} }
func (s *Service) List(ctx context.Context, limit int) ([]View, error) { return List(ctx, s.DB, limit) }
func (s *Service) Get(ctx context.Context, id string) (View, error)    { return s.Current(ctx, id) }
func (s *Service) Current(ctx context.Context, id string) (View, error) {
	return Current(ctx, s.Store, s.DB, id, time.Now())
}
func (s *Service) Create(ctx context.Context, req contextbrief.Request, auto bool) (View, error) {
	r, err := Create(ctx, s.DB, req, auto, time.Now())
	if err != nil {
		return View{}, err
	}
	return s.Current(ctx, r.ID)
}
func (s *Service) UpdateAutoMaintain(ctx context.Context, id string, auto bool, version int64) (View, error) {
	_, err := UpdateAutoMaintain(ctx, s.DB, id, auto, version, time.Now())
	if err != nil {
		return View{}, err
	}
	return s.Current(ctx, id)
}
func (s *Service) Delete(ctx context.Context, id string, version int64) error {
	return Delete(ctx, s.DB, id, version)
}
func (s *Service) Enqueue(ctx context.Context, id, request string) (string, string, error) {
	job, _, err := Enqueue(ctx, s.DB, s.Store, id, request, time.Now())
	if err != nil {
		return "", "", err
	}
	j, err := process.Get(ctx, s.DB, job)
	if err != nil {
		return "", "", err
	}
	return job, j.Status, nil
}
