// Package transcript describes optional grouping for interactive output.
package transcript

import (
	"fmt"
	"io"
)

// GroupWriter creates a writer for one independent transcript group. Creating
// a group does not emit output; its first visible write establishes the boundary.
type GroupWriter interface {
	NewOutputGroup() io.Writer
}

// Grouped reports whether a writer uses interactive transcript spacing.
// Renderers can expose the capability of their underlying writer via this method.
func Grouped(out io.Writer) bool {
	if status, ok := out.(interface{ OutputGroupsEnabled() bool }); ok {
		return status.OutputGroupsEnabled()
	}
	_, ok := out.(GroupWriter)
	return ok
}

// NewGroup preserves ordinary writers' output behavior.
func NewGroup(out io.Writer) io.Writer {
	if writer, ok := out.(GroupWriter); ok && Grouped(out) {
		return writer.NewOutputGroup()
	}
	return out
}

// NewSubGroup creates an inline group for a sub-action belonging to the
// preceding parent activity (for example, one call in a parallel batch).
// Ordinary writers retain their plain output behavior.
func NewSubGroup(out io.Writer) io.Writer {
	if writer, ok := out.(interface{ NewSubActionGroup() io.Writer }); ok && Grouped(out) {
		return writer.NewSubActionGroup()
	}
	return NewGroup(out)
}

// PrintNotice lets interactive displays present a notice as a distinct group.
// Ordinary writers retain their plain line of output.
func PrintNotice(out io.Writer, message string) {
	if writer, ok := out.(interface{ WriteNotice(string) }); ok && Grouped(out) {
		writer.WriteNotice(message)
		return
	}
	fmt.Fprintln(NewGroup(out), message)
}

// ActionWriter lets an interactive viewer animate an operation independently
// of its detailed output. EndAction makes subsequent writes its retained summary.
// An empty completion leaves the following output visible (warnings and failures).
type ActionWriter interface {
	io.Writer
	// lastSubAction marks the final child of a parallel batch (tree rendering);
	// it is false for ordinary actions and non-final sub-actions.
	StartAction(operation, label, summary string, lastSubAction bool)
	EndAction(completed string)
	SetPreview(text string, partial bool)
}

// Details returns a detail-only writer. Inline output (such as a diff preview)
// continues the preceding group without adding a separator.
func Details(out io.Writer, inline bool) io.Writer {
	if writer, ok := out.(interface{ NewDetailGroup(bool) io.Writer }); ok {
		return writer.NewDetailGroup(inline)
	}
	if inline {
		return out
	}
	return NewGroup(out)
}
