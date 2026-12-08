// Command katabira-plugin-echo is a sample katabira provider plugin. It needs
// no API key: every model request is answered with a successful node result
// whose output is the latest user message, after an optional prefix. Use it
// to try plugins and as a starting point for a real provider.
//
// profiles.yml:
//
//	profiles:
//	  main:
//	    providers:
//	      echo:
//	        prefix: "echo: "
package main

import (
	"context"
	"encoding/json"
	"iter"
	"strings"

	"github.com/mashiike/katabira/pkg/katabiraplugin"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

type echoSettings struct {
	Prefix string `json:"prefix"`
}

type echoProvider struct {
	prefix string
}

func (p *echoProvider) Configure(_ context.Context, settings katabiraplugin.Settings) error {
	var s echoSettings
	if err := settings.Decode(&s); err != nil {
		return err
	}
	p.prefix = s.Prefix
	return nil
}

func (p *echoProvider) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		answer, err := json.Marshal(map[string]string{"status": "success", "output": p.prefix + latestUserText(req)})
		if err != nil {
			yield(nil, err)
			return
		}
		yield(&model.LLMResponse{
			Content:      genai.NewContentFromText(string(answer), genai.RoleModel),
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

func latestUserText(req *model.LLMRequest) string {
	for i := len(req.Contents) - 1; i >= 0; i-- {
		content := req.Contents[i]
		if content == nil || content.Role != genai.RoleUser {
			continue
		}
		var text strings.Builder
		for _, part := range content.Parts {
			text.WriteString(part.Text)
		}
		if text.Len() > 0 {
			return text.String()
		}
	}
	return ""
}

func main() {
	katabiraplugin.ServeProvider(&echoProvider{})
}
