package katabira

import (
	"errors"
	"fmt"
	"mime"
	"strings"
)

// runRequest is the request of one run: its text, which Skill nodes receive
// as their first message, and value, which input() calls. value decodes the
// request again on every call, so a template that changes the value it got
// cannot change what another call returns.
type runRequest struct {
	text  string
	value func() (any, error)
}

// newRunRequest returns the request of a run whose body arrived with
// mediaType, for an endpoint input schema or "" without one.
func newRunRequest(schema, mediaType string, body []byte) runRequest {
	return runRequest{
		text:  string(body),
		value: func() (any, error) { return decodeInputValue(schema, mediaType, body) },
	}
}

// inputMediaType returns the media type of a Content-Type value in lower case
// and without parameters, or "" when contentType is empty or not a
// type/subtype media type. A media type whose parameters cannot be parsed is
// still returned, so that application/json with a broken charset is JSON.
func inputMediaType(contentType string) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) || !strings.Contains(mediaType, "/") {
		return ""
	}
	return mediaType
}

// isJSONMediaType reports whether a run input with this media type is JSON:
// application/json, or an application type with the +json suffix such as
// application/problem+json.
func isJSONMediaType(mediaType string) bool {
	return mediaType == "application/json" || (strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json"))
}

// decodeInputValue is what input() returns when a node runs. With an endpoint
// input schema it is the validated object, decoded like a node output with a
// schema. Otherwise a JSON media type gives the JSON value of body, and any
// other media type, including none, gives body as text.
func decodeInputValue(schema, mediaType string, body []byte) (any, error) {
	if schema != "" {
		value, err := decodeOutputValue(schema, body)
		if err != nil {
			return nil, fmt.Errorf("input: %w", err)
		}
		return value, nil
	}
	if isJSONMediaType(mediaType) {
		value, err := decodeJSONValue(body)
		if err != nil {
			return nil, fmt.Errorf("input is not JSON: %w", err)
		}
		return value, nil
	}
	return string(body), nil
}
