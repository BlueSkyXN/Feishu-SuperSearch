package larkcli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/BlueSkyXN/Feishu-SuperSearch/kernel"
)

func detailRequest(source kernel.SourceID, id string, projection kernel.ProjectionSet) kernel.ProviderFetchRequest {
	return kernel.ProviderFetchRequest{Ref: kernel.ObjectRef{Source: source, NativeID: id}, Projection: projection, Identity: kernel.Identity{Mode: kernel.IdentityUser, Profile: "work"}}
}

func TestBatchMessagesMatchRequestedIDsWithoutReadingThreads(t *testing.T) {
	r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"items":[
		{"message_id":"om_b","chat_id":"oc_group","msg_type":"text","body":{"content":"{\"text\":\"B\"}"},"quoted":{"markdown":"其他消息","doc_token":"dox_other"}},
		{"message_id":"om_other","body":{"content":"other"}},
		{"message_id":"om_a","chat_id":"oc_group","thread_id":"omt_one","msg_type":"text","body":{"content":"{\"text\":\"A\"}"}}]}}`)}}
	p := providerForSource(t, r, Config{}, kernel.SourceMessages)
	artifacts, err := p.Fetch(t.Context(), []kernel.ProviderFetchRequest{
		detailRequest(kernel.SourceMessages, "om_a", kernel.ProjectionContent|kernel.ProjectionContext),
		detailRequest(kernel.SourceMessages, "om_b", kernel.ProjectionContent),
	})
	if err != nil || len(artifacts) != 2 || len(r.calls) != 1 {
		t.Fatalf("count=%d calls=%d err=%v", len(artifacts), len(r.calls), err)
	}
	if artifacts[0].Chunks[0].Text != "A" || artifacts[1].Chunks[0].Text != "B" || artifacts[0].Metadata["context"].(map[string]any)["scope"] != "metadata" {
		t.Fatalf("invalid pairing or context: %+v", artifacts)
	}
	if rels := artifacts[1].Relations; len(rels) != 1 || rels[0].To.NativeID != "oc_group" {
		t.Fatalf("wrong relations for om_b: %+v", rels)
	}
	got := strings.Join(r.last.Args, " ")
	for _, want := range []string{"--profile work api GET /open-apis/im/v1/messages/mget", `"message_ids":["om_a","om_b"]`, "--as user --format json"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing %s", got, want)
		}
	}
}

func TestExpandMessageKeepsOnlyItsOwnRelations(t *testing.T) {
	r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"items":[{
		"message_id":"om_root","doc_token":"dox_own","sender":{"open_id":"ou_own"},
		"body":{"markdown":"当前消息 https://example.feishu.cn/docx/dox_body"},"mentions":[{"id":{"open_id":"ou_mentioned"}}],
		"quoted":{"doc_token":"dox_other","open_id":"ou_other","markdown":"https://example.feishu.cn/docx/other"}
	}]}}`)}}
	p := providerForSource(t, r, Config{}, kernel.SourceMessages)
	req := detailRequest(kernel.SourceMessages, "om_root", kernel.ProjectionRelations)
	rels, err := p.Expand(t.Context(), kernel.ProviderExpandRequest{Ref: req.Ref, Identity: req.Identity})
	var ids []string
	for _, rel := range rels {
		ids = append(ids, rel.To.NativeID)
	}
	if err != nil || !slices.Equal(ids, []string{"dox_body", "dox_own", "ou_own", "ou_mentioned"}) {
		t.Fatalf("message relation targets=%v err=%v", ids, err)
	}
}

func TestBatchMeetingPartialAndAmbiguousResults(t *testing.T) {
	r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":{"meetings":[
		{"meeting_id":"2","error":"permission denied"},
		{"meeting_id":"3","topic":"first"},{"meeting_id":"3","topic":"other"},
		{"meeting_id":"1","topic":"评审","minute_token":"minutes1"}]}}`)}}
	p := providerForSource(t, r, Config{}, kernel.SourceMeetings)
	var reqs []kernel.ProviderFetchRequest
	for _, id := range []string{"1", "2", "3", "4", "5,6"} {
		reqs = append(reqs, detailRequest(kernel.SourceMeetings, id, kernel.ProjectionContent|kernel.ProjectionRelations))
	}
	out, err := p.Fetch(t.Context(), reqs)
	if len(r.calls) != 1 || !strings.Contains(strings.Join(r.last.Args, " "), "--meeting-ids 1,2,3,4 --as user") || len(out) != 1 || out[0].Ref.NativeID != "1" || out[0].Chunks[0].Text != "评审" || len(out[0].Relations) != 1 {
		t.Fatalf("cmd=%v out=%v err=%v", r.last.Args, out, err)
	}
	detail := kernel.DetailFromError(err)
	if detail == nil || detail.Subtype != "partial_fetch" {
		t.Fatalf("expected partial fetch: %v", err)
	}
	objects := detail.Details["objects"].(map[string]any)
	for id, want := range map[string]kernel.ErrorType{"2": kernel.ErrMissingScope, "3": kernel.ErrVersionIncompatible, "4": kernel.ErrNotFound, "5,6": kernel.ErrInvalidRequest} {
		if item, ok := objects[id].(*kernel.ErrorDetail); !ok || item.Type != want {
			t.Fatalf("id=%s result=%+v want=%s", id, item, want)
		}
	}
	if _, err := json.Marshal(detail); err != nil {
		t.Fatal(err)
	}
}

func TestBatchMinutesAndFailedEnvelopes(t *testing.T) {
	reqs := []kernel.ProviderFetchRequest{detailRequest(kernel.SourceMinutes, "one", kernel.ProjectionSummary), detailRequest(kernel.SourceMinutes, "two", kernel.ProjectionSummary)}
	body := `{"minutes":[{"minute_token":"two","artifacts":{"summary":"第二份"}},{"minute_token":"one","artifacts":{"summary":"第一份"}}]}`
	r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":` + body + `}`)}}
	p := providerForSource(t, r, Config{}, kernel.SourceMinutes)
	out, err := p.Fetch(t.Context(), reqs)
	if err != nil || len(out) != 2 || out[0].Summary.Text != "第一份" || out[1].Summary.Text != "第二份" || len(r.calls) != 1 || !strings.Contains(strings.Join(r.last.Args, " "), "--minute-tokens one,two --summary --todo") {
		t.Fatalf("out=%+v cmd=%v err=%v", out, r.last.Args, err)
	}
	r.result = CommandResult{Stdout: []byte(`{"ok":false,"data":` + body + `}`), ExitCode: 1}
	out, err = p.Fetch(t.Context(), reqs)
	if len(out) != 0 || err == nil {
		t.Fatalf("failed envelope leaked results: %+v %v", out, err)
	}
	reqs[1].Projection = kernel.ProjectionContent
	if p.canBatch(reqs) {
		t.Fatal("transcript must use a separate directory and call")
	}
	reqs[1].Projection = kernel.ProjectionStructure
	if p.canBatch(reqs) {
		t.Fatal("different minute projections must not share flags")
	}
	reqs[1].Projection = reqs[0].Projection
	reqs[1].Identity.Profile = "other"
	if p.canBatch(reqs) {
		t.Fatal("different identities must never share a call")
	}
}

func TestSingleDetailReadsOnlyTheRequestedObject(t *testing.T) {
	for _, tc := range []struct {
		source        kernel.SourceID
		id, raw, want string
	}{
		{kernel.SourceMessages, "om_main", `{"items":[{"message_id":"om_sibling","body":{"content":"other"},"chat_id":"oc_other"},{"message_id":"om_main","body":{"content":"requested"},"chat_id":"oc_main"}]}`, "oc_main"},
		{kernel.SourceMeetings, "m_main", `{"meetings":[{"meeting_id":"m_sibling","topic":"other","minute_token":"obc_other"},{"meeting_id":"m_main","topic":"requested","minute_token":"obc_main"}]}`, "obc_main"},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":` + tc.raw + `}`)}}
			p := providerForSource(t, r, Config{}, tc.source)
			req := detailRequest(tc.source, tc.id, kernel.ProjectionContent|kernel.ProjectionRelations)
			out, err := p.Fetch(t.Context(), []kernel.ProviderFetchRequest{req})
			if err != nil || len(out) != 1 || len(out[0].Chunks) != 1 || out[0].Chunks[0].Text != "requested" {
				t.Fatalf("wrong content: %v err=%v", out, err)
			}
			raw, _ := json.Marshal(out[0].Metadata)
			if strings.Contains(string(raw), "other") {
				t.Fatal("metadata kept a different object")
			}
			rels, err := p.Expand(t.Context(), kernel.ProviderExpandRequest{Ref: req.Ref, Identity: req.Identity})
			if err != nil || len(rels) != 1 || rels[0].To.NativeID != tc.want {
				t.Fatalf("cross-object relations: %+v %v", rels, err)
			}
		})
	}
}

func TestSingleDetailRejectsUnmatchedOrDuplicateIDs(t *testing.T) {
	for _, tc := range []struct {
		source kernel.SourceID
		raw    string
		want   kernel.ErrorType
	}{
		{kernel.SourceMessages, `{"items":[{"message_id":"foreign","content":"not mine"}]}`, kernel.ErrNotFound},
		{kernel.SourceMessages, `{"items":[{"message_id":"one","content":"a"},{"message_id":"one","content":"b"}]}`, kernel.ErrVersionIncompatible},
		{kernel.SourceMeetings, `{"meetings":[{"meeting_id":"one","topic":"not available","error":"permission denied"}]}`, kernel.ErrMissingScope},
		{kernel.SourceMinutes, `{"minutes":[{"minute_token":"one","status":"processing"}]}`, kernel.ErrUpstreamTransient},
	} {
		r := &fakeRunner{result: CommandResult{Stdout: []byte(`{"ok":true,"data":` + tc.raw + `}`)}}
		p := providerForSource(t, r, Config{}, tc.source)
		proj := kernel.ProjectionContent
		if tc.source == kernel.SourceMinutes {
			proj = kernel.ProjectionSummary
		}
		out, err := p.Fetch(t.Context(), []kernel.ProviderFetchRequest{detailRequest(tc.source, "one", proj)})
		if len(out) != 0 || err == nil || kernel.DetailFromError(err).Type != tc.want {
			t.Errorf("%s want %s got %d items, %v", tc.source, tc.want, len(out), err)
		}
	}
}
