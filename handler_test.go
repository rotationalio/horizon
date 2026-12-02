package horizon_test

import (
	"bytes"
	"context"
	"encoding/json"

	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.rtnl.ai/horizon/actions"
	"go.rtnl.ai/horizon/attachments"
	"go.rtnl.ai/horizon/errors"
	"go.rtnl.ai/horizon/modality"
	"go.rtnl.ai/horizon/prompts"
	"go.rtnl.ai/horizon/provider"
	providermock "go.rtnl.ai/horizon/provider/mock"
	"go.rtnl.ai/horizon/schema"
	"go.rtnl.ai/horizon/task"
	"go.rtnl.ai/horizon/task/mock"
)

// Verifies routed inference, action-log JSON, and usage with a cached mock provider.
func TestHandlerInference(t *testing.T) {
	// Return predictable content and usage without making a real provider request.
	config := testProviderConfig()
	instance := providermock.New(config.ID)
	instance.OnGenerate = func(_ context.Context, request *provider.Request) (*provider.Response, error) {
		require.Equal(t, "test-model", request.Model)
		return &provider.Response{
			Model: "test-model",
			Output: prompts.Prompts{
				{Role: prompts.RoleAssistant, Content: "generated"},
			},
			Usage: provider.Usage{
				InputTokens:  2,
				OutputTokens: 3,
				TotalTokens:  5,
			},
		}, nil
	}

	// Seed the provider cache so normal task execution resolves this mock instance.
	h := newTestHorizon(t, testFactory(func(context.Context) (task.Runner, error) {
		return noopRunner(), nil
	}))
	_, err := h.GetOrCreateProvider(config, instance)
	require.NoError(t, err)

	// Register a task and exercise inference through the real router and handler.
	handler := h.Handler()
	handler.Router().Insert("/task", &task.Task{
		Model:    task.Model{Slug: "test-model"},
		Provider: &config,
		Output:   &schema.Output{Modality: modality.Text},
	})

	// Perform an HTTP request to the task endpoint with a response recorder.
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/task", nil))

	// Decode the HTTP body to verify the public Output JSON, not just process state.
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "application/json", response.Header().Get("Content-Type"))
	var output task.Output
	require.NoError(t, json.NewDecoder(response.Body).Decode(&output))
	require.Equal(t, "generated", output.Output)

	// The handler round-trips the array-shaped action log, including typed enums
	// and generation payloads; decoded logs can still produce the conversation.
	require.Equal(t, 4, output.Actions.Len())
	entries := output.Actions.Entries()
	require.Equal(t, actions.TypeGenerationRequest, entries[1].Type)
	require.Equal(t, actions.EntityModel, entries[1].Receiver)
	require.Equal(t, entries[1].CorrelationID, entries[2].CorrelationID)
	require.Equal(t, actions.TypeMessage, entries[3].Type)
	require.Equal(t, entries[2].CorrelationID, entries[3].CorrelationID)
	require.Equal(t, "generated", output.Messages()[0].Content)

	// Preserve provider-reported accounting and ensure the request generated once.
	require.Equal(t, "test-model", output.Model.Slug)
	require.Equal(t, uint64(1), output.Usage.Invocations)
	require.Equal(t, int64(2), output.Usage.InputTokens)
	require.Equal(t, int64(3), output.Usage.OutputTokens)
	require.Equal(t, int64(5), output.Usage.TotalTokens)
	require.Equal(t, 1, instance.Calls(t, providermock.Generate))
}

// Invalid action payloads must not turn successful inference into a failed or
// truncated HTTP response, including when the output contains attachments.
func TestHandlerActionEncodingFailure(t *testing.T) {
	for _, multipartOutput := range []bool{false, true} {
		name := "JSON"
		if multipartOutput {
			name = "Multipart"
		}
		t.Run(name, func(t *testing.T) {
			// Fail encoding only inside the log; the generated answer and any
			// returned attachment must remain usable by the client.
			config := testProviderConfig()
			instance := providermock.New(config.ID)
			instance.OnGenerate = func(context.Context, *provider.Request) (*provider.Response, error) {
				response := &provider.Response{
					Output: prompts.Prompts{{Role: prompts.RoleAssistant, Type: prompts.TypeMessage, Content: "generated"}},
					Meta:   provider.Meta{"unsupported": make(chan int)},
				}
				if multipartOutput {
					response.Attachments = attachments.Attachments{{Filename: "result.txt", Data: []byte("file content"), ContentType: "text/plain"}}
				}
				return response, nil
			}
			h := newTestHorizon(t, testFactory(func(context.Context) (task.Runner, error) { return noopRunner(), nil }))
			_, err := h.GetOrCreateProvider(config, instance)
			require.NoError(t, err)
			handler := h.Handler()
			handler.Router().Insert("/task", &task.Task{
				Model: task.Model{Slug: "test-model"}, Provider: &config, Output: &schema.Output{Modality: modality.Text},
			})

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/task", nil))
			require.Equal(t, http.StatusOK, response.Code)

			// Decode the actual response envelope, whether it is a JSON body or
			// the output part of a multipart body.
			var body io.Reader = response.Body
			var parts *multipart.Reader
			if multipartOutput {
				mediaType, params, err := mime.ParseMediaType(response.Header().Get("Content-Type"))
				require.NoError(t, err)
				require.Equal(t, "multipart/form-data", mediaType)
				parts = multipart.NewReader(response.Body, params["boundary"])
				part, err := parts.NextPart()
				require.NoError(t, err)
				require.Equal(t, "output", part.FormName())
				body = part
			} else {
				require.Equal(t, "application/json", response.Header().Get("Content-Type"))
			}
			var output task.Output
			require.NoError(t, json.NewDecoder(body).Decode(&output))
			require.Equal(t, "generated", output.Output)
			require.Equal(t, task.OutcomeSucceeded, output.Outcome)
			require.Equal(t, uint64(1), output.Usage.Invocations)

			// Only the unencodable generation response becomes an error event;
			// the request and delivered conversation survive the round trip.
			entries := output.Actions.Entries()
			require.Len(t, entries, 4)
			require.Equal(t, actions.TypeGenerationRequest, entries[1].Type)
			require.Equal(t, actions.TypeError, entries[2].Type)
			require.Equal(t, uint64(3), entries[2].Sequence)
			require.Equal(t, actions.EntitySystem, entries[2].Sender)
			require.Equal(t, actions.EntitySystem, entries[2].Receiver)
			require.Equal(t, entries[1].CorrelationID, entries[2].CorrelationID)
			require.Equal(t, "error encoding action: json: unsupported type: chan int", entries[2].Error)
			require.Equal(t, actions.TypeMessage, entries[3].Type)
			require.Equal(t, entries[2].CorrelationID, entries[3].CorrelationID)
			require.Len(t, output.Messages(), 1)
			require.Equal(t, "generated", output.Messages()[0].Content)

			// Log encoding failures must not discard or corrupt attachment parts.
			if multipartOutput {
				part, err := parts.NextPart()
				require.NoError(t, err)
				require.Equal(t, "result.txt", part.FileName())
				data, err := io.ReadAll(part)
				require.NoError(t, err)
				require.Equal(t, "file content", string(data))
				_, err = parts.NextPart()
				require.ErrorIs(t, err, io.EOF)
			}
		})
	}
}

// Verifies routed requests preserve GET, JSON, multipart input, and output handling.
func TestHandler(t *testing.T) {
	tests := []struct {
		name        string
		request     func(*testing.T) *http.Request
		attachments bool
	}{
		{
			name: "Get",
			request: func(t *testing.T) *http.Request {
				return httptest.NewRequest(http.MethodGet, "/task?context=value", nil)
			},
		},
		{
			name: "Post",
			request: func(t *testing.T) *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/task", strings.NewReader(`{"context":"value"}`))
				req.Header.Set("Content-Type", "application/json")
				return req
			},
		},
		{
			name:        "Multipart",
			request:     multipartRequest,
			attachments: true,
		},
		{
			name: "ReplyAttachments",
			request: func(t *testing.T) *http.Request {
				return httptest.NewRequest(http.MethodGet, "/task?context=value", nil)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created, processed := 0, 0
			var processor *mock.InputProcessor
			h := newTestHorizon(t, testFactory(func(context.Context) (task.Runner, error) {
				created++
				runner := selectedRunner()
				runner.OnFinalize = func(_ context.Context, output *task.Output, _ error) error {
					output.Output = "Hello, world!"
					if tt.name == "ReplyAttachments" {
						output.Attachments = attachments.Attachments{{Filename: "test.txt", Data: []byte("Generated file content."), ContentType: "text/plain"}}
					}
					return nil
				}
				processor = &mock.InputProcessor{OnProcessInput: func(input *task.Input) (*task.Input, error) {
					processed++
					require.Equal(t, "value", input.Context["context"])
					if tt.attachments {
						require.Len(t, input.Attachments, 1)
						require.Equal(t, "test.txt", input.Attachments[0].Filename)
						require.Equal(t, []byte("This is an attached file."), input.Attachments[0].Data)
					}
					return input, nil
				}}
				return struct {
					*mock.Runner
					*mock.InputProcessor
				}{Runner: runner, InputProcessor: processor}, nil
			}))
			_, err := h.GetOrCreateProvider(testProviderConfig(), readyProvider())
			require.NoError(t, err)
			tsk := &task.Task{Input: &schema.Input{Modality: modality.Text | modality.Document}, Output: &schema.Output{Modality: modality.Text}}
			handler := h.Handler()
			handler.Router().Insert("/task", tsk)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, tt.request(t))

			require.Equal(t, http.StatusOK, response.Code)
			require.Equal(t, 1, created)
			require.Equal(t, 1, processed)
			processor.AssertCalled(t, mock.ProcessInput, 1)
			require.Nil(t, tsk.Provider)
			if tt.name == "ReplyAttachments" {
				mediaType, params, err := mime.ParseMediaType(response.Header().Get("Content-Type"))
				require.NoError(t, err)
				require.Equal(t, "multipart/form-data", mediaType)
				reader := multipart.NewReader(response.Body, params["boundary"])
				part, err := reader.NextPart()
				require.NoError(t, err)
				require.Equal(t, "output", part.FormName())
				var output task.Output
				require.NoError(t, json.NewDecoder(part).Decode(&output))
				require.Equal(t, task.OutcomeSucceeded, output.Outcome)
				require.Equal(t, "Hello, world!", output.Output)
				require.Positive(t, output.Actions.Len(), "multipart JSON must retain the action log")
				part, err = reader.NextPart()
				require.NoError(t, err)
				require.Equal(t, "test.txt", part.FileName())
				data, err := io.ReadAll(part)
				require.NoError(t, err)
				require.Equal(t, "Generated file content.", string(data))
				_, err = reader.NextPart()
				require.ErrorIs(t, err, io.EOF)
			} else {
				require.Equal(t, "application/json", response.Header().Get("Content-Type"))
				var output task.Output
				require.NoError(t, json.NewDecoder(response.Body).Decode(&output))
				require.Equal(t, task.OutcomeSucceeded, output.Outcome)
				require.Equal(t, "Hello, world!", output.Output)
				require.Positive(t, output.Actions.Len())
				if tt.attachments {
					files := output.Actions.Entries()[0].Attachments
					require.Len(t, files, 1)
					require.Equal(t, "test.txt", files[0].Filename)
					require.Equal(t, "f8c31ab7b3ec231ac30f5121f5159ddce601f3e5db46047def2bd9fba7ae9e65", files[0].SHA256)
					require.Equal(t, len("This is an attached file."), files[0].Size)
				}
			}
		})
	}
}

// Verifies route and input failures do not allocate runners, while execution
// failures produce JSON error responses through the same handler.
func TestHandlerErrors(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		task        *task.Task
		body        string
		factoryErr  bool
		prepareErr  bool
		finalizeErr bool
		status      int
		created     int
	}{
		{
			name:   "NotFound",
			path:   "/missing",
			task:   &task.Task{Output: &schema.Output{}},
			body:   `{}`,
			status: http.StatusNotFound,
		},
		{
			name:   "BadRequest",
			path:   "/task",
			task:   &task.Task{Output: &schema.Output{}},
			body:   `invalid`,
			status: http.StatusBadRequest,
		},
		{
			name:   "UnprocessableEntity",
			path:   "/task",
			task:   &task.Task{Input: &schema.Input{Modality: modality.Image}, Output: &schema.Output{}},
			body:   `{"context":"value"}`,
			status: http.StatusUnprocessableEntity,
		},
		{
			name:       "Factory",
			path:       "/task",
			task:       &task.Task{Output: &schema.Output{}},
			body:       `{}`,
			factoryErr: true,
			status:     http.StatusInternalServerError,
			created:    1,
		},
		{
			name:       "Prepare",
			path:       "/task",
			task:       &task.Task{Output: &schema.Output{}},
			body:       `{}`,
			prepareErr: true,
			status:     http.StatusInternalServerError,
			created:    1,
		},
		{
			name:        "Finalize",
			path:        "/task",
			task:        &task.Task{Output: &schema.Output{}},
			body:        `{}`,
			finalizeErr: true,
			status:      http.StatusInternalServerError,
			created:     1,
		},
		{
			name:        "InvalidOutput",
			path:        "/task",
			task:        &task.Task{Output: &schema.Output{Modality: modality.Image}},
			body:        `{}`,
			finalizeErr: true,
			status:      http.StatusInternalServerError,
			created:     1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created := 0
			h := newTestHorizon(t, testFactory(func(context.Context) (task.Runner, error) {
				created++
				if tt.factoryErr {
					return nil, errors.New("factory failed: fake-secret")
				}
				runner := selectedRunner()
				if tt.prepareErr {
					runner.OnPrepare = func(context.Context, *task.Task) error { return errors.New("prepare failed: fake-secret") }
				}
				if tt.finalizeErr {
					runner.OnFinalize = func(_ context.Context, output *task.Output, _ error) error {
						output.Output = "partial-secret"
						return errors.New("finalize failed: fake-secret")
					}
				}
				return runner, nil
			}))
			_, err := h.GetOrCreateProvider(testProviderConfig(), readyProvider())
			require.NoError(t, err)
			h.Handler().Router().Insert("/task", tt.task)
			response := httptest.NewRecorder()
			h.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body)))
			require.Equal(t, tt.status, response.Code)
			require.Equal(t, "application/json", response.Header().Get("Content-Type"))
			require.Equal(t, tt.created, created)
			require.True(t, json.Valid(response.Body.Bytes()))
			require.NotContains(t, response.Body.String(), "fake-secret")
			require.NotContains(t, response.Body.String(), "partial-secret")
		})
	}
}

// Verifies callers can insert, replace, retrieve, and remove routes on Horizon's handler.
func TestHandlerRoutes(t *testing.T) {
	h := newTestHorizon(t, testFactory(func(context.Context) (task.Runner, error) {
		runner := selectedRunner()
		var name string
		prepare := runner.OnPrepare
		runner.OnPrepare = func(ctx context.Context, tsk *task.Task) error {
			name = tsk.Name
			return prepare(ctx, tsk)
		}
		runner.OnFinalize = func(_ context.Context, output *task.Output, _ error) error {
			output.Output = name
			return nil
		}
		return runner, nil
	}))
	_, err := h.GetOrCreateProvider(testProviderConfig(), readyProvider())
	require.NoError(t, err)
	handler := h.Handler()
	first := &task.Task{Name: "first", Output: &schema.Output{Modality: modality.Text}}
	require.False(t, handler.Router().Insert("/task", first))
	require.Equal(t, 1, handler.Router().Size())
	found, ok := handler.Router().Get("/task")
	require.True(t, ok)
	require.Same(t, first, found)
	for _, name := range []string{"first", "replacement"} {
		if name == "replacement" {
			require.True(t, handler.Router().Insert("/task", &task.Task{Name: name, Output: &schema.Output{Modality: modality.Text}}))
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/task", nil))
		require.Equal(t, http.StatusOK, response.Code)
		var output task.Output
		require.NoError(t, json.NewDecoder(response.Body).Decode(&output))
		require.Equal(t, name, output.Output)
	}
	require.True(t, handler.Router().Remove("/task"))
	require.False(t, handler.Router().Remove("/task"))
	require.Zero(t, handler.Router().Size())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/task", nil))
	require.Equal(t, http.StatusNotFound, response.Code)
}

// Verifies the handler can be mounted directly on a standard-library HTTP mux.
func TestHandlerServeMux(t *testing.T) {
	h := newTestHorizon(t, testFactory(func(context.Context) (task.Runner, error) {
		return noopRunner(), nil
	}))
	config := testProviderConfig()
	_, err := h.GetOrCreateProvider(config, readyProvider())
	require.NoError(t, err)
	h.Handler().Router().Insert("/task", &task.Task{
		Provider: &config,
		Output:   &schema.Output{Modality: modality.Text},
	})
	mux := http.NewServeMux()
	mux.Handle("/", h.Handler())
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/task", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "application/json", response.Header().Get("Content-Type"))
}

// Verifies simultaneous HTTP executions have isolated runner state while routes change.
func TestHandlerConcurrent(t *testing.T) {
	const requests = 12
	var created atomic.Int64
	h := newTestHorizon(t, testFactory(func(context.Context) (task.Runner, error) {
		id := created.Add(1)
		runner := selectedRunner()
		runner.OnFinalize = func(_ context.Context, output *task.Output, _ error) error {
			output.Output = id
			return nil
		}
		return runner, nil
	}))
	_, err := h.GetOrCreateProvider(testProviderConfig(), readyProvider())
	require.NoError(t, err)
	handler := h.Handler()
	first := &task.Task{Output: &schema.Output{Modality: modality.Text}}
	second := &task.Task{Name: "replacement", Output: &schema.Output{Modality: modality.Text}}
	handler.Router().Insert("/task", first)
	responses := make(chan *httptest.ResponseRecorder, requests)
	updated := make(chan struct{})
	go func() {
		defer close(updated)
		for range requests {
			handler.Router().Insert("/task", second)
			handler.Router().Insert("/task", first)
		}
	}()
	for range requests {
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/task", nil))
			responses <- response
		}()
	}
	ids := make(map[float64]bool)
	for range requests {
		response := <-responses
		require.Equal(t, http.StatusOK, response.Code)
		var output task.Output
		require.NoError(t, json.NewDecoder(response.Body).Decode(&output))
		id, ok := output.Output.(float64)
		require.True(t, ok)
		ids[id] = true
	}
	<-updated
	require.Len(t, ids, requests)
	require.EqualValues(t, requests, created.Load())
	require.Nil(t, first.Provider)
	require.Nil(t, second.Provider)
}

// Builds multipart input containing context and one file attachment.
func multipartRequest(t *testing.T) *http.Request {
	t.Helper()
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	require.NoError(t, writer.WriteField("context", `"value"`))
	part, err := writer.CreateFormFile("file", "test.txt")
	require.NoError(t, err)
	_, err = part.Write([]byte("This is an attached file."))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	request := httptest.NewRequest(http.MethodPost, "/task", body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}
