package agent

import (
	"context"
	"fmt"
	"strings"

	"qcode/internal/llm"
	"qcode/internal/redaction"
	"qcode/internal/trace"
	"qcode/internal/transcript"
)

type responseLifecycle interface {
	BeginResponse()
	EndResponse()
}

type thinkingLifecycle interface {
	BeginThinking()
	EndThinking()
}

type lineStreamingWriter interface {
	StreamChunkCompletesLine(string) bool
}

// streamOutput renders one provider response. Its pending redaction text and
// thinking/spacing state belong to that response, including on cancellation.
type streamOutput struct {
	agent    *Agent
	ctx      context.Context
	task     *trace.Task
	span     *trace.Span
	redactor *redaction.Stream
	lines    lineStreamingWriter
	style    thinkingLifecycle

	phase             string
	thinking          bool
	wroteText         bool
	separatedActivity bool
}

func (a *Agent) newStreamOutput(ctx context.Context, task *trace.Task, span *trace.Span) *streamOutput {
	lines, _ := a.out.(lineStreamingWriter)
	style, _ := a.out.(thinkingLifecycle)
	return &streamOutput{
		agent: a, ctx: ctx, task: task, span: span,
		redactor: a.redaction.Stream(redaction.Terminal), lines: lines, style: style,
	}
}

func (s *streamOutput) handleEvent(event llm.StreamEvent) {
	if s.ctx.Err() != nil || event.Text == "" {
		return
	}
	// Providers sometimes emit whitespace-only padding before a tool call.
	// Once output starts, whitespace is part of the response.
	if !s.wroteText && strings.TrimSpace(event.Text) == "" {
		return
	}
	phase := "Receiving model response"
	if event.Kind == llm.StreamThinking {
		phase = "Receiving model thinking"
	}
	if s.phase != phase {
		s.agent.reportProgress(phase)
		s.phase = phase
	}

	willRenderLine := s.lines != nil && (s.lines.StreamChunkCompletesLine(event.Text) || (event.Kind == llm.StreamOutput && s.thinking))
	if willRenderLine || s.lines == nil && !s.wroteText {
		s.task.Suspend()
		s.span.Suspend()
	}
	if !s.separatedActivity && (willRenderLine || s.lines == nil) {
		s.agent.trace.SeparateActivity()
		s.separatedActivity = true
	}
	out := s.agent.out
	if event.Kind == llm.StreamThinking && !s.thinking {
		fmt.Fprint(out, s.redactor.Flush())
		if s.style != nil {
			s.style.BeginThinking()
		}
		s.thinking = true
	} else if event.Kind == llm.StreamOutput && s.thinking {
		fmt.Fprint(out, s.redactor.Flush())
		if s.style != nil {
			s.style.EndThinking()
		} else {
			fmt.Fprintln(out)
		}
		s.thinking = false
	}
	s.wroteText = true
	fmt.Fprint(out, s.redactor.Feed(event.Text))
	if willRenderLine {
		s.task.Resume()
	}
}

func (s *streamOutput) finish() {
	s.agent.reportProgress("")
	if s.lines != nil && s.wroteText {
		s.task.Suspend()
		s.span.Suspend()
	}
	if s.wroteText && !s.separatedActivity {
		s.agent.trace.SeparateActivity()
	}
	out := s.agent.out
	fmt.Fprint(out, s.redactor.Flush())
	if s.thinking && s.style != nil {
		s.style.EndThinking()
	}
	if s.wroteText && !transcript.Grouped(out) {
		fmt.Fprintln(out)
	}
	if lifecycle, ok := out.(responseLifecycle); ok {
		lifecycle.EndResponse()
	}
}
