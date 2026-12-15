package main

import (
	"errors"
	"regexp"

	"github.com/google/uuid"
)

const maxContext = 180000
const maxCodeRepairs = 2

var rolePattern = regexp.MustCompile(`[^A-Za-z0-9_]`)

type validator func(object) (object, error)
type assignment struct {
	role, instruction string
	payload           object
	integrations      bool
	validate          validator
	check             func(object, int) (object, error)
}

type reply struct {
	Output  string
	Timeout bool
}

func (e *engine) turn(args object) (string, error) {
	var answer reply
	done := make(chan error, 1)
	go func() { done <- e.host("run_specialist", args, &answer) }()
	select {
	case <-e.ctx.Done():
		return "", e.ctx.Err()
	case err := <-done:
		if err != nil {
			return "", errors.New("Specialist could not complete this task. Retry to continue from saved results.")
		}
		if answer.Timeout {
			return "", errors.New("Specialist exceeded 180 seconds. Retry to continue from saved results, or split this assignment into a smaller scope.")
		}
		return answer.Output, nil
	}
}

func (e *engine) specialist(a assignment) (object, error) {
	prompt := encoded(a.payload)
	if size(prompt) > maxContext {
		return nil, errors.New("This specialist's context is too large. Split the process or reduce the assigned scope; no source was truncated.")
	}
	handle := uuid.NewString()
	defer func() { _ = e.host("finish", object{"handle": handle}, nil) }()
	formatRepair := false
	attempts := 0
	for {
		result, err := e.validatedTurn(a, handle, prompt, &formatRepair)
		if err != nil {
			return nil, err
		}
		if a.check == nil {
			return result, nil
		}
		feedback, err := a.check(result, attempts)
		if err != nil {
			return nil, err
		}
		result["validation"] = feedback
		result["repairAttempts"] = attempts
		if yes(feedback["valid"]) || attempts >= maxCodeRepairs {
			return result, nil
		}
		attempts++
		prompt = encoded(object{
			"assignment":       a.payload,
			"previousDraft":    result,
			"correction":       "Fix these Engine validation errors and return complete source/summary/notes JSON. Preserve the approved plan and business policy. If a fix requires changing policy, explain that blocker in the summary and notes.",
			"validationErrors": feedback,
		})
		if size(prompt) > maxContext {
			result["repairBlocked"] = "Correction context exceeds the supported size; split this assignment."
			return result, nil
		}
	}
}

func (e *engine) validatedTurn(a assignment, handle, prompt string, formatRepair *bool) (object, error) {
	for {
		raw, err := e.turn(object{
			"handle":       handle,
			"name":         "process_" + rolePattern.ReplaceAllString(a.role, "_"),
			"instruction":  a.instruction,
			"integrations": a.integrations,
			"prompt":       prompt,
			"timeout":      180,
		})
		if err != nil {
			return nil, err
		}
		result, err := objectReply(raw)
		if err == nil {
			result, err = a.validate(result)
		}
		if err != nil {
			if *formatRepair {
				return nil, err
			}
			*formatRepair = true
			prompt = encoded(object{
				"assignment": a.payload,
				"correction": err.Error() + " Return a corrected complete JSON object, preserving the assignment.",
			})
			if size(prompt) > maxContext {
				return nil, err
			}
			continue
		}

		return result, nil
	}
}
