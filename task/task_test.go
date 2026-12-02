package task_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"go.rtnl.ai/horizon/attachments"
	"go.rtnl.ai/horizon/capabilities"
	"go.rtnl.ai/horizon/errors"
	"go.rtnl.ai/horizon/metadata"
	"go.rtnl.ai/horizon/modality"
	"go.rtnl.ai/horizon/params"
	"go.rtnl.ai/horizon/prompts"
	"go.rtnl.ai/horizon/prompts/templates"
	"go.rtnl.ai/horizon/provider"
	"go.rtnl.ai/horizon/provider/auth"
	"go.rtnl.ai/horizon/schema"
	"go.rtnl.ai/horizon/task"
	"go.rtnl.ai/ulid"
	"go.rtnl.ai/x/mime"
	"go.rtnl.ai/x/validation"
	"go.yaml.in/yaml/v3"
)

// Verifies execution copies isolate task configuration while preserving nil fields.
func TestTaskClone(t *testing.T) {
	t.Run("mutable configuration", func(t *testing.T) {
		original := &task.Task{
			Model:        task.Model{Parameters: params.New(map[string]any{"temperature": 0.5})},
			Input:        &schema.Input{Schema: &schema.Schema{Name: "input"}},
			Output:       &schema.Output{Schema: &schema.Schema{Name: "output"}},
			Prompts:      templates.Templates{nil, {Content: "original"}},
			Capabilities: []capabilities.Name{"original"},
			Metadata: map[string]any{
				"execution": "release",
				"nested":    map[string]any{"labels": []any{"original"}},
			},
			Provider: &provider.Config{
				DefaultModel: "original-model",
				Credentials:  auth.NewNone(),
			},
		}
		cloned := original.Clone()
		require.Equal(t, original, cloned)
		require.NotSame(t, original, cloned)
		cloned.Model.Parameters.Set("temperature", 1.0)
		cloned.Input.Schema.Name = "changed input"
		cloned.Output.Schema.Name = "changed output"
		cloned.Prompts[1].Content = "changed prompt"
		cloned.Capabilities[0] = "changed"
		cloned.Metadata["execution"] = "changed"
		cloned.Metadata["nested"].(map[string]any)["labels"].([]any)[0] = "changed"
		cloned.Provider.DefaultModel = "changed-model"
		cloned.Provider.Credentials = auth.NewAPIKey("new-key")
		require.NotSame(t, original.Provider, cloned.Provider)
		require.Equal(t, "original-model", original.Provider.DefaultModel)
		require.Equal(t, auth.TypeNone, original.Provider.Credentials.Type())
		require.Equal(t, "input", original.Input.Schema.Name)
		require.Equal(t, "output", original.Output.Schema.Name)
		require.Equal(t, "original", original.Prompts[1].Content)
		require.Equal(t, capabilities.Name("original"), original.Capabilities[0])
		require.Equal(t, "release", original.Metadata["execution"])
		require.Equal(t, "original", original.Metadata["nested"].(map[string]any)["labels"].([]any)[0])

		value, ok := original.Model.Parameters.Get("temperature")
		require.True(t, ok)
		require.Equal(t, 0.5, value)
	})

	t.Run("nil task", func(t *testing.T) {
		var original *task.Task
		require.Nil(t, original.Clone())
	})

	t.Run("empty task", func(t *testing.T) {
		original := &task.Task{}
		cloned := original.Clone()
		require.Equal(t, original, cloned)
		require.Nil(t, cloned.Metadata)
	})

	t.Run("nil schemas", func(t *testing.T) {
		original := &task.Task{Input: &schema.Input{}, Output: &schema.Output{}}
		cloned := original.Clone()
		require.Nil(t, cloned.Input.Schema)
		require.Nil(t, cloned.Output.Schema)
		require.NotSame(t, original.Input, cloned.Input)
		require.NotSame(t, original.Output, cloned.Output)
	})
}

// Verifies task provider configuration and built-in credentials round-trip in files.
func TestTaskSerialization(t *testing.T) {
	id := ulid.MustParse("01ARZ3NDEKTSV4RRFFQ69G5FAV")
	for _, format := range []string{"JSON", "YAML"} {
		t.Run(format, func(t *testing.T) {
			for _, selected := range []bool{false, true} {
				name := "unselected"
				if selected {
					name = "selected"
				}
				t.Run(name, func(t *testing.T) {
					original := task.Task{
						ID:      id,
						Model:   task.Model{Slug: "model"},
						Output:  &schema.Output{Modality: modality.Text},
						Prompts: templates.Templates{},
					}
					if selected {
						original.Provider = &provider.Config{
							ID:           id,
							APIType:      provider.APITypeMock,
							ProviderType: provider.ProviderTypeMock,
							DefaultModel: "model",
							Credentials:  auth.NewAPIKey("exported-secret"),
						}

					}
					var data []byte
					var err error
					var decoded task.Task
					if format == "JSON" {
						data, err = json.Marshal(original)
						require.NoError(t, err)
						err = json.Unmarshal(data, &decoded)
					} else {
						data, err = yaml.Marshal(original)
						require.NoError(t, err)
						err = yaml.Unmarshal(data, &decoded)
					}
					require.NoError(t, err)
					require.Equal(t, original, decoded)
					if selected {
						require.Contains(t, string(data), "provider")
						require.Contains(t, string(data), "exported-secret")
					} else {
						require.NotContains(t, string(data), "credentials")
					}
				})
			}
		})
	}
}

// Verifies optional application metadata round-trips while legacy and empty tasks omit it.
func TestTaskMetadataSerialization(t *testing.T) {
	for _, format := range []string{"JSON", "YAML"} {
		t.Run(format, func(t *testing.T) {
			marshal := func(value task.Task) ([]byte, error) {
				if format == "JSON" {
					return json.Marshal(value)
				}
				return yaml.Marshal(value)
			}
			unmarshal := func(data []byte, value *task.Task) error {
				if format == "JSON" {
					return json.Unmarshal(data, value)
				}
				return yaml.Unmarshal(data, value)
			}

			// Existing task documents without metadata remain valid and omit the field.
			legacy := task.Task{Output: &schema.Output{Modality: modality.Text}}
			data, err := marshal(legacy)
			require.NoError(t, err)
			require.NotContains(t, string(data), "metadata")
			var decoded task.Task
			require.NoError(t, unmarshal(data, &decoded))
			require.Nil(t, decoded.Metadata)

			// Empty metadata is also omitted, while populated metadata round-trips.
			legacy.Metadata = map[string]any{}
			data, err = marshal(legacy)
			require.NoError(t, err)
			require.NotContains(t, string(data), "metadata")

			legacy.Metadata = map[string]any{
				"string": "usage-only",
				"int":    42,
				"float":  3.14,
				"bool":   true,
				"null":   nil,
				"nested": map[string]any{"items": []any{"value", 7}},
			}
			data, err = marshal(legacy)
			require.NoError(t, err)
			require.NoError(t, unmarshal(data, &decoded))

			// JSON has one numeric type; decoding into any produces float64.
			want := metadata.Metadata{
				"string": "usage-only",
				"int":    42.0,
				"float":  3.14,
				"bool":   true,
				"null":   nil,
				"nested": map[string]any{"items": []any{"value", 7.0}},
			}
			if format == "YAML" {
				want["int"] = 42
				want["nested"] = metadata.Metadata{"items": []any{"value", 7}}
			}
			require.Equal(t, want, decoded.Metadata)
		})
	}
}

func TestTaskValidate(t *testing.T) {
	testCases := []struct {
		name string
		task *task.Task
		err  error
	}{
		{
			name: "no provider",
			task: &task.Task{
				Input:  &schema.Input{Modality: modality.Text},
				Output: &schema.Output{Modality: modality.Text},
			},
			err: validation.Error(validation.Missing("provider")),
		},
		{
			name: "no modality restrictions",
			task: &task.Task{
				Input:  &schema.Input{},
				Output: &schema.Output{},
				Provider: &provider.Config{
					APIType: provider.APITypeOpenAIChatCompletions,
				},
			},
		},
		{
			name: "chat completions does not support image generation",
			task: &task.Task{
				Input:  &schema.Input{Modality: modality.Text},
				Output: &schema.Output{Modality: modality.Image},
				Provider: &provider.Config{
					APIType: provider.APITypeOpenAIChatCompletions,
				},
			},
			err: validation.Error(validation.Incorrect("output.modality", "output modality image is not supported by the provider")),
		},
		{
			name: "responses does not support genomic",
			task: &task.Task{
				Input:  &schema.Input{Modality: modality.Genomic},
				Output: &schema.Output{Modality: modality.Text},
				Provider: &provider.Config{
					APIType: provider.APITypeOpenAIResponses,
				},
			},
			err: validation.Error(validation.Incorrect("input.modality", "input modality genomic is not supported by the provider")),
		},
		{
			name: "responses supports image to image",
			task: &task.Task{
				Input:  &schema.Input{Modality: modality.Image},
				Output: &schema.Output{Modality: modality.Image},
				Provider: &provider.Config{
					APIType: provider.APITypeOpenAIResponses,
				},
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.err != nil {
				require.Error(t, testCase.task.Validate(), "expected an error")
			} else {
				require.NoError(t, testCase.task.Validate())
			}
		})
	}
}

func TestValidateInput(t *testing.T) {
	testCases := []struct {
		name  string
		task  *task.Task
		input *task.Input
		err   error
	}{
		{
			name: "no input required",
			task: &task.Task{},
		},
		{
			name:  "context only",
			task:  &task.Task{Input: &schema.Input{Modality: modality.Text}},
			input: &task.Input{Context: prompts.Context{prompts.DefaultContextKey: "text"}},
		},
		{
			name: "context and attachments",
			task: &task.Task{Input: &schema.Input{Modality: modality.Text | modality.Image}},
			input: &task.Input{Context: prompts.Context{prompts.DefaultContextKey: "text"}, Attachments: attachments.Attachments{
				{ContentType: "text/plain"},
				{ContentType: "image/png"},
			}},
		},
		{
			name:  "missing input",
			task:  &task.Task{Input: &schema.Input{Modality: modality.Text}},
			input: &task.Input{},
			err:   errors.ErrMissingInput,
		},
		{
			name: "bad content type",
			task: &task.Task{Input: &schema.Input{Modality: modality.Text}},
			input: &task.Input{Attachments: attachments.Attachments{
				{ContentType: "not/a/content/type"},
			}},
			err: errors.New("invalid mime type"),
		},
		{
			name:  "schema missing modality",
			task:  &task.Task{Input: &schema.Input{Modality: modality.Image}},
			input: &task.Input{Context: prompts.Context{prompts.DefaultContextKey: "text"}},
			err:   validation.Incorrect("input.modality", "input modality Text is not supported by the task"),
		},
		{
			name: "attachment not supported",
			task: &task.Task{Input: &schema.Input{Modality: modality.Text}},
			input: &task.Input{Attachments: attachments.Attachments{
				{ContentType: "application/pdf"},
			}},
			err: validation.Incorrect("input.modality", "input modality Document is not supported by the task"),
		},
		{
			name: "only one attachment supported",
			task: &task.Task{Input: &schema.Input{Modality: modality.Text}},
			input: &task.Input{Attachments: attachments.Attachments{
				{ContentType: "text/plain"},
				{ContentType: "application/pdf"},
			}},
			err: validation.Incorrect("input.modality", "input modality Document is not supported by the task"),
		},
		{
			name:  "invalid input",
			task:  &task.Task{Input: &schema.Input{Modality: modality.Text, Schema: &schema.Schema{Data: `{"type":"object","properties":{"name":{"type":"number"}}}`}}},
			input: &task.Input{Context: prompts.Context{"name": "John"}},
			err:   errors.ErrInvalidInput,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			err := testCase.task.ValidateInput(testCase.input)
			if testCase.err != nil {
				require.Error(t, err)
				require.ErrorContains(t, err, testCase.err.Error())
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestValidateOutput(t *testing.T) {
	testCases := []struct {
		name   string
		task   *task.Task
		output *task.Output
		err    error
	}{
		{
			name: "no output schema",
			task: &task.Task{},
		},
		{
			name:   "JSON only response",
			task:   &task.Task{Output: &schema.Output{Modality: modality.Text}},
			output: &task.Output{Output: `{"name": "John"}`},
		},
		{
			name:   "JSON and attachments",
			task:   &task.Task{Output: &schema.Output{Modality: modality.Text | modality.Image | modality.Document}},
			output: &task.Output{Output: `{"name": "John"}`, Attachments: attachments.Attachments{{ContentType: "image/png"}}},
		},
		{
			name:   "unknown modality",
			task:   &task.Task{Output: &schema.Output{}},
			output: &task.Output{Attachments: attachments.Attachments{{ContentType: "not-a-mimetype"}}},
			err:    errors.ErrUnknownOutputModality,
		},
		{
			name:   "attachment not supported",
			task:   &task.Task{Output: &schema.Output{Modality: modality.Audio}},
			output: &task.Output{Attachments: attachments.Attachments{{ContentType: "image/png"}}},
			err:    errors.ErrUnexpectedOutputModality,
		},
		{
			name: "only one attachment supported",
			task: &task.Task{Output: &schema.Output{Modality: modality.Text}},
			output: &task.Output{Attachments: attachments.Attachments{
				{ContentType: "text/plain"},
				{ContentType: "application/pdf"},
			}},
			err: errors.ErrUnexpectedOutputModality,
		},
		{
			name:   "invalid input",
			task:   &task.Task{Output: &schema.Output{Modality: modality.Text, Schema: &schema.Schema{MimeType: mime.ApplicationSchemaJSON, Data: `{"type":"object","properties":{"name":{"type":"number"}}}`}}},
			output: &task.Output{Output: `{"name": "John"}`},
			err:    errors.ErrInvalidOutput,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			err := testCase.task.ValidateOutput(testCase.output)
			if testCase.err != nil {
				require.Error(t, err)
				require.ErrorContains(t, err, testCase.err.Error())
			} else {
				require.NoError(t, err)
			}
		})
	}
}
