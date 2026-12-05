package protocol

import (
	"encoding/json"
	"fmt"
)

const Version = 1

type Envelope struct {
	V    int    `json:"v"`
	Type string `json:"type"`
}

type Task struct {
	ID           string `json:"id"`
	Content      string `json:"content"`
	ProjectName  string `json:"project_name,omitempty"`
	SectionName  string `json:"section_name,omitempty"`
	Breadcrumb   string `json:"breadcrumb,omitempty"`
	ProgressHint string `json:"progress_hint,omitempty"`
	Due          string `json:"due,omitempty"`
	Priority     int    `json:"priority,omitempty"`
	ParentID     string `json:"parent_id,omitempty"`
}

type State struct {
	V             int    `json:"v"`
	Type          string `json:"type"` // "state"
	InstanceID    string `json:"instance_id"`
	TS            int64  `json:"ts"`   // unix seconds when state was produced
	Mode          string `json:"mode"` // not_working | working
	LostSeconds   int64  `json:"lost_seconds"`
	WorkSeconds   int64  `json:"work_seconds"`
	FajrSeconds   int64  `json:"fajr_remaining_seconds"`
	Refusals      int    `json:"refusals"`
	RefusalsLimit int    `json:"refusals_limit"`
	BreaksLeft    int    `json:"breaks_left"`
	BreakMinutes  []int  `json:"break_minutes"`
	Advice        string `json:"advice"`

	// Todoist task integration (optional).
	ActiveTask     *Task  `json:"active_task,omitempty"`
	TaskPickMode   bool   `json:"task_pick_mode,omitempty"`
	TaskCandidates []Task `json:"task_candidates,omitempty"`
	TaskPickIndex  int    `json:"task_pick_index,omitempty"`
	TaskPickTotal  int    `json:"task_pick_total,omitempty"`
	TaskSyncError  string `json:"task_sync_error,omitempty"`
	TodoistEnabled bool   `json:"todoist_enabled,omitempty"`
}

type Dismiss struct {
	V          int    `json:"v"`
	Type       string `json:"type"` // "dismiss"
	InstanceID string `json:"instance_id"`
}

type Answer struct {
	V            int    `json:"v"`
	Type         string `json:"type"` // "answer"
	InstanceID   string `json:"instance_id"`
	Screen       string `json:"screen"`
	Action       string `json:"action"` // start | not_yet | break | still_working | stopped | select_task | complete_task | switch_task
	BreakMinutes int    `json:"break_minutes,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
}

type Escape struct {
	V          int    `json:"v"`
	Type       string `json:"type"` // "escape"
	InstanceID string `json:"instance_id"`
	Screen     string `json:"screen"`
}

func NewState() State {
	return State{V: Version, Type: "state"}
}

func NewDismiss(instanceID string) Dismiss {
	return Dismiss{V: Version, Type: "dismiss", InstanceID: instanceID}
}

func Marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func DecodeType(line []byte) (string, error) {
	var env Envelope
	if err := json.Unmarshal(line, &env); err != nil {
		return "", err
	}
	if env.V != Version {
		return "", fmt.Errorf("unsupported protocol version %d", env.V)
	}
	return env.Type, nil
}

type CtlRequest struct {
	V       int    `json:"v"`
	Type    string `json:"type"`    // "ctl"
	Command string `json:"command"` // status | start | stop | task_list | task_current | task_select | task_done | task_sync
	JSON    bool   `json:"json,omitempty"`
	TaskID  string `json:"task_id,omitempty"`
}

type StatusResponse struct {
	V                int    `json:"v"`
	Type             string `json:"type"` // "status"
	Mode             string `json:"mode"`
	LostSeconds      int64  `json:"lost_seconds"`
	WorkedSeconds    int64  `json:"worked_seconds"`
	SuspendedSeconds int64  `json:"suspended_seconds"`
	FajrInSeconds    int64  `json:"fajr_in_seconds"`
	Refusals         int    `json:"refusals"`
	RefusalsLimit    int    `json:"refusals_limit"`
	BreaksLeft       int    `json:"breaks_left"`
	BreaksPerDay     int    `json:"breaks_per_day"`
	EscapeCount      int    `json:"escape_count"`
	OverlayActive    bool   `json:"overlay_active"`
	Asleep           bool   `json:"asleep"`
}

type OkResponse struct {
	V    int    `json:"v"`
	Type string `json:"type"` // "ok"
}

type ErrorResponse struct {
	V     int    `json:"v"`
	Type  string `json:"type"` // "error"
	Error string `json:"error"`
}

type TaskListResponse struct {
	V          int    `json:"v"`
	Type       string `json:"type"` // "task_list"
	ActiveTask *Task  `json:"active_task,omitempty"`
	Tasks      []Task `json:"tasks"`
	SyncError  string `json:"sync_error,omitempty"`
}

type TaskCurrentResponse struct {
	V          int    `json:"v"`
	Type       string `json:"type"` // "task_current"
	ActiveTask *Task  `json:"active_task,omitempty"`
}
