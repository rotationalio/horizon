package task

import (
	"fmt"
	"slices"

	"go.rtnl.ai/horizon/capabilities"
	"go.rtnl.ai/horizon/errors"
	"go.rtnl.ai/horizon/metadata"
	"go.rtnl.ai/horizon/modality"
	"go.rtnl.ai/horizon/params"
	"go.rtnl.ai/horizon/prompts/templates"
	"go.rtnl.ai/horizon/provider"
	"go.rtnl.ai/horizon/schema"
	"go.rtnl.ai/ulid"
	"go.rtnl.ai/x/mime"
	"go.rtnl.ai/x/semver"
	"go.rtnl.ai/x/validation"
)

//============================================================================
// Detailed Task Data Definitions
//============================================================================

// A collection of [Task]s.
type Tasks []Task

// A single, independent unit of work that can be executed, including all of the
// necessary inputs, outputs, clients, capabilities, and other configuration.
type Task struct {
	ID           ulid.ULID           `json:"id,omitempty" yaml:"id,omitempty" msg:"id,omitempty"`                               // The ID of the task
	Slug         string              `json:"slug" yaml:"slug" msg:"slug"`                                                       // The slug of the task
	Name         string              `json:"name" yaml:"name" msg:"name"`                                                       // The name of the task
	Description  string              `json:"description,omitempty" yaml:"description,omitempty" msg:"description,omitempty"`    // The description of the task
	Version      semver.Version      `json:"version" yaml:"version" msg:"version"`                                              // The version of the task
	Input        *schema.Input       `json:"input,omitempty" yaml:"input,omitempty" msg:"input,omitempty"`                      // The input schema of the task
	Output       *schema.Output      `json:"output" yaml:"output" msg:"output"`                                                 // The output type of the task
	Model        Model               `json:"model" yaml:"model" msg:"model"`                                                    // The Model used for the task
	Prompts      templates.Templates `json:"prompts" yaml:"prompts" msg:"prompts"`                                              // The prompts used for the task
	Capabilities []capabilities.Name `json:"capabilities,omitempty" yaml:"capabilities,omitempty" msg:"capabilities,omitempty"` // The capabilities enabled for the task
	Metadata     metadata.Metadata   `json:"metadata,omitempty" yaml:"metadata,omitempty" msg:"metadata,omitempty"`             // Application-specific metadata for the task

	// Task Execution Configuration
	Provider *provider.Config `json:"provider,omitempty" yaml:"provider,omitempty" msg:"provider,omitempty"` // The inference provider used for the task
}

// Defines the model used for a task by its slug and model parameters. The model is
// converted into the correct identifying LLM or VLM on provider request.
type Model struct {
	Slug       string         `json:"slug" yaml:"slug" msg:"slug"`
	Parameters *params.Params `json:"parameters,omitempty" yaml:"parameters,omitempty" msg:"parameters,omitempty"`
}

// Performs static validation of the task.
func (t *Task) Validate() (err error) {
	if t.Provider == nil {
		return errors.ErrProviderRequired
	}

	if t.Input != nil {
		if missing := t.Input.Modality &^ t.Provider.APIType.InputModality(); missing != 0 {
			err = validation.Error(err, validation.Incorrect("input.modality", fmt.Sprintf("input modality %s is not supported by the provider", missing.String())))
		}
	}

	if t.Output != nil {
		if missing := t.Output.Modality &^ t.Provider.APIType.OutputModality(); missing != 0 {
			err = validation.Error(err, validation.Incorrect("output.modality", fmt.Sprintf("output modality %s is not supported by the provider", missing.String())))
		}
	}

	return err
}

// Validate the task against the input.
func (t *Task) ValidateInput(input *Input) (err error) {
	// Task should be able to handle the input modality.
	if t.Input != nil {
		var m modality.Modality
		if m, err = input.Modality(); err != nil {
			return err
		}

		// If the task has a modality then there must be an input.
		if !t.Input.Modality.IsZero() && m.IsZero() {
			return errors.ErrMissingInput
		}

		if missing := m &^ t.Input.Modality; missing != 0 {
			return validation.Incorrect("input.modality", fmt.Sprintf("input modality %s is not supported by the task", missing.String()))
		}

		// Validate the context against the input schema if it exists.
		if t.Input.Schema != nil {
			if err = t.Input.Schema.Validate(input.Context); err != nil {
				return errors.Join(errors.ErrInvalidInput, err)
			}
		}
	}

	return nil
}

// Validate the task against the output.
func (t *Task) ValidateOutput(output *Output) (err error) {
	if t.Output != nil {
		var m modality.Modality
		if m, err = output.Modality(); err != nil {
			return errors.ErrUnknownOutputModality
		}

		// Ensure the modality of the output matches the schema.
		if missing := m &^ t.Output.Modality; missing != 0 {
			return errors.Join(errors.ErrUnexpectedOutputModality, errors.New(fmt.Sprintf("output modality %s is not compatible with the task", missing.String())))
		}

		// Validate the output against the schema
		// FIXME: Only JSON schemas are supported
		if t.Output.Schema != nil && t.Output.Schema.MimeType == mime.ApplicationSchemaJSON {
			if err = t.Output.Schema.Validate(output.Output); err != nil {
				return errors.Join(errors.ErrInvalidOutput, err)
			}
		}
	}

	return nil
}

// Clone copies a task's mutable configuration for an execution.
func (t *Task) Clone() *Task {
	if t == nil {
		return nil
	}
	cloned := *t
	cloned.Capabilities = slices.Clone(t.Capabilities)
	cloned.Metadata = t.Metadata.Clone()
	cloned.Model.Parameters = t.Model.Parameters.Clone()
	if t.Provider != nil {
		config := *t.Provider
		cloned.Provider = &config
	}
	if t.Input != nil {
		input := *t.Input
		cloned.Input = &input
		if t.Input.Schema != nil {
			schema := *t.Input.Schema
			input.Schema = &schema
		}
	}
	if t.Output != nil {
		output := *t.Output
		cloned.Output = &output
		if t.Output.Schema != nil {
			schema := *t.Output.Schema
			output.Schema = &schema
		}
	}
	if t.Prompts != nil {
		cloned.Prompts = make(templates.Templates, len(t.Prompts))
		for i, template := range t.Prompts {
			if template != nil {
				copy := *template
				cloned.Prompts[i] = &copy
			}
		}
	}
	return &cloned
}
