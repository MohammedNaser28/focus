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
	Action       string `json:"action"` // start | not_yet | break | still_working | stopped
	BreakMinutes int    `json:"break_minutes,omitempty"`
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
	Command string `json:"command"` // status | start | stop
	JSON    bool   `json:"json,omitempty"`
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
