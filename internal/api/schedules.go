package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleSchedules(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		list, err := s.store.ListSchedules(ctx)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPost:
		var rec store.ScheduleRecord
		if !decodeRequest(w, r, &rec) {
			return
		}
		if _, err := s.store.GetWorkflow(ctx, rec.WorkflowID); err != nil {
			writeError(w, http.StatusBadRequest, "workflowId does not exist")
			return
		}
		if rec.Timezone == "" {
			rec.Timezone = "UTC"
		}
		next, err := executor.NextScheduleTime(rec.Kind, rec.CronExpr, rec.IntervalSeconds, rec.Timezone, time.Now().UTC())
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		rec.NextRunAt = &next
		rec.ExecutionIdentity = requestAdmissionIdentity(ctx)
		rec.CreatedBy = rec.ExecutionIdentity.MemberID
		saved, err := s.store.PutSchedule(ctx, rec)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, saved)
	}
}

func (s *Server) handleScheduleByID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		rec, err := s.store.GetSchedule(ctx, id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rec)
	case http.MethodPut:
		var rec store.ScheduleRecord
		if !decodeRequest(w, r, &rec) {
			return
		}
		rec.ID = id
		rec.KeepCadence = true
		rec.ExecutionIdentity = requestAdmissionIdentity(ctx)
		rec.CreatedBy = rec.ExecutionIdentity.MemberID
		if _, err := s.store.GetWorkflow(ctx, rec.WorkflowID); err != nil {
			writeError(w, http.StatusBadRequest, "workflowId does not exist")
			return
		}
		if rec.Timezone == "" {
			rec.Timezone = "UTC"
		}
		if rec.Enabled {
			next, err := executor.NextScheduleTime(rec.Kind, rec.CronExpr, rec.IntervalSeconds, rec.Timezone, time.Now().UTC())
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			rec.NextRunAt = &next
		}
		saved, err := s.store.PutSchedule(ctx, rec)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		if err := s.store.DeleteSchedule(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleSchedulePause(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if err := s.store.UpdateScheduleState(r.Context(), id, store.ScheduleStatePatch{HasEnabled: true, Enabled: false}); err != nil {
		s.writeStoreError(w, err)
		return
	}
	rec, err := s.store.GetSchedule(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleScheduleResume(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	cur, err := s.store.GetSchedule(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	next, err := executor.NextScheduleTime(cur.Kind, cur.CronExpr, cur.IntervalSeconds, cur.Timezone, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.UpdateScheduleState(r.Context(), id, store.ScheduleStatePatch{
		HasEnabled: true, Enabled: true, HasNextRun: true, NextRunAt: &next,
	}); err != nil {
		s.writeStoreError(w, err)
		return
	}
	cur, err = s.store.GetSchedule(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cur)
}

func (s *Server) handleScheduleTrigger(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sched := executor.NewScheduler(s.store, s.executor, time.Minute)
	del, err := sched.TriggerNow(r.Context(), r.PathValue("id"), time.Now().UTC(), requestAdmissionIdentity(r.Context()))
	if err != nil {
		if errors.Is(err, store.ErrAdmissionActor) {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		if del.RunID != "" && errors.Is(err, store.ErrUnavailable) {
			del.Status, del.Error, del.CursorAfter = store.DeliveryTriggered, "", ""
			writeJSON(w, http.StatusAccepted, del)
			return
		}
		if del.ID == "" || errors.Is(err, store.ErrUnavailable) {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusConflict, del)
		return
	}
	writeJSON(w, http.StatusAccepted, del)
}

func (s *Server) handleScheduleDeliveries(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.store.ListScheduleDeliveries(r.Context(), r.PathValue("id"), limit)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}
