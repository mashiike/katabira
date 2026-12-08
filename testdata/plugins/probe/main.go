// Command probe is a test plugin. The latest user message selects what it
// answers: "env:NAME" returns the variable or <unset>, "size" returns the
// length of the message, "big:N" answers with N bytes, "wait" blocks until the call is canceled, "panic"
// panics, "describe" reports the request's function declarations and system
// instruction, "tool" answers with a function call and usage metadata, and
// other text is echoed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"strconv"
	"strings"

	"github.com/mashiike/katabira/pkg/katabiraplugin"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

type probe struct{}

func (probe) Configure(_ context.Context, settings katabiraplugin.Settings) error {
	var s struct {
		Fail    string `json:"fail"`
		Account string `json:"account"`
		Ratio   string `json:"ratio"`
	}
	if err := settings.Decode(&s); err != nil {
		return err
	}
	if s.Fail != "" {
		return errors.New(s.Fail)
	}
	return nil
}

func answer(text string) *model.LLMResponse {
	data, err := json.Marshal(map[string]string{"status": "success", "output": text})
	if err != nil {
		panic(err)
	}
	return &model.LLMResponse{Content: genai.NewContentFromText(string(data), genai.RoleModel), TurnComplete: true}
}

func (probe) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		text := ""
		if n := len(req.Contents); n > 0 && len(req.Contents[n-1].Parts) > 0 {
			text = req.Contents[n-1].Parts[0].Text
		}
		switch {
		case strings.HasPrefix(text, "env:"):
			value, ok := os.LookupEnv(strings.TrimPrefix(text, "env:"))
			if !ok {
				value = "<unset>"
			}
			yield(answer(value), nil)
		case strings.HasPrefix(text, "big:"):
			n, err := strconv.Atoi(strings.TrimPrefix(text, "big:"))
			if err != nil {
				yield(nil, err)
				return
			}
			yield(answer(strings.Repeat("y", n)), nil)
		case strings.HasPrefix(text, "size"):
			yield(answer(strconv.Itoa(len(text))), nil)
		case text == "wait":
			<-ctx.Done()
			yield(nil, ctx.Err())
		case text == "panic":
			panic("probe was asked to panic")
		case text == "describe":
			declarations, instruction := 0, ""
			if req.Config != nil {
				for _, tool := range req.Config.Tools {
					declarations += len(tool.FunctionDeclarations)
				}
				if req.Config.SystemInstruction != nil && len(req.Config.SystemInstruction.Parts) > 0 {
					instruction = req.Config.SystemInstruction.Parts[0].Text
				}
			}
			yield(answer(fmt.Sprintf("%d:%s", declarations, instruction)), nil)
		case text == "tool":
			yield(&model.LLMResponse{
				Content:       &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "Read", Args: map[string]any{"path": "a.txt"}}}}},
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3},
				FinishReason:  genai.FinishReasonStop,
				TurnComplete:  true,
			}, nil)
		default:
			yield(answer(req.Model+":"+text), nil)
		}
	}
}

func (probe) WebSearch(_ context.Context, modelName, query string) (katabiraplugin.WebResult, error) {
	return katabiraplugin.WebResult{Content: modelName + " searched " + query, Sources: []katabiraplugin.WebSource{{URL: "https://example.com/", Title: "Example"}}}, nil
}

func (probe) WebFetch(_ context.Context, modelName, rawURL string) (katabiraplugin.WebResult, error) {
	return katabiraplugin.WebResult{Content: modelName + " fetched " + rawURL, Sources: []katabiraplugin.WebSource{{URL: rawURL}}}, nil
}

func main() {
	katabiraplugin.ServeProvider(probe{})
}
