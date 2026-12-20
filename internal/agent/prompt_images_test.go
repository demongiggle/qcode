package agent

import (
	"testing"

	"qcode/internal/llm"
	"qcode/internal/session"
)

func TestPromptImagesFollowRequestAndSteer(t *testing.T) {
	m, p := steeringFixture(t, 3, &steeringTools{})
	submit := func(intent session.SubmissionIntent, parent, data string) string {
		t.Helper()
		input := session.PromptSubmission{AgentID: "main", ObservedTaskID: parent, Intent: intent}
		for _, b := range []byte(data) {
			input.Images = append(input.Images, llm.Image{MediaType: "image/png", Data: []byte{b}})
		}
		sub, err := m.SubmitPrompt(input)
		if err != nil {
			t.Fatal(err)
		}
		return sub.RequestID
	}
	check := func(want string) {
		t.Helper()
		request := nextSteeringRequest(t, p)
		last := request.Messages[len(request.Messages)-1]
		var got []byte
		for _, img := range last.Images {
			got = append(got, img.Data...)
		}
		if last.Role != "user" || len(last.Images) != len(want) || string(got) != want {
			t.Fatalf("got %q with %d images, want %q", got, len(last.Images), want)
		}
	}
	id := submit(session.IntentAutomatic, "", "ab")
	check("ab")
	queued := submit(session.IntentQueue, "", "c")
	submit(session.IntentSteer, id, "d")
	submit(session.IntentSteer, id, "ef")
	p.replies <- finalSteeringResponse("obsolete")
	check("ef")
	p.replies <- finalSteeringResponse("updated")
	waitSteeringResult(t, m, id)
	check("c")
	p.replies <- finalSteeringResponse("done")
	waitSteeringResult(t, m, queued)
}
