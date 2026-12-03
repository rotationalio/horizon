package schema

import (
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"go.rtnl.ai/horizon/errors"
	"go.rtnl.ai/horizon/modality"
	"go.rtnl.ai/x/mime"
	"go.rtnl.ai/x/semver"
)

// Defines a schema for an input or output of a task based on the MIME type.
// The schema can be a JSON Schema, a YAML Schema, a XML Schema, etc.
type Schema struct {
	Name        string         `json:"name,omitempty" yaml:"name,omitempty" msg:"name,omitempty"`                      // The name of the schema
	Description string         `json:"description,omitempty" yaml:"description,omitempty" msg:"description,omitempty"` // The description of the schema
	Strict      bool           `json:"strict,omitempty" yaml:"strict,omitempty" msg:"strict,omitempty"`                // Whether to enable strict schema adherence when generating the output
	MimeType    mime.Type      `json:"mimetype" yaml:"mimetype" msg:"mimetype"`                                        // The MIME type of the schema
	Version     semver.Version `json:"version" yaml:"version" msg:"version"`                                           // The version of the schema
	URI         string         `json:"uri,omitempty" yaml:"uri,omitempty" msg:"uri,omitempty"`                         // The URI of the schema definition (usually JSON)
	Data        string         `json:"data,omitempty" yaml:"data,omitempty" msg:"data,omitempty"`                      // The schema definition (usually JSON)
}

// Clone returns an independent copy of the schema. A nil receiver returns nil.
func (s *Schema) Clone() *Schema {
	if s == nil {
		return nil
	}
	cloned := *s
	return &cloned
}

// Resolve the JSON schema from the schema data.
func (s *Schema) Resolve() (resolved *jsonschema.Resolved, err error) {
	var (
		data   any
		ok     bool
		raw    json.RawMessage
		schema jsonschema.Schema
	)

	if data, err = s.Schema(); err != nil {
		return nil, err
	}

	if raw, ok = data.(json.RawMessage); !ok {
		return nil, errors.ErrInvalidJSONSchema
	}

	if err = json.Unmarshal(raw, &schema); err != nil {
		return nil, errors.Join(errors.ErrInvalidJSONSchema, err)
	}

	if resolved, err = schema.Resolve(nil); err != nil {
		return nil, errors.Join(errors.ErrInvalidJSONSchema, err)
	}

	return resolved, nil
}

// Validate the JSON schema against the data.
func (s *Schema) Validate(data any) (err error) {
	var resolved *jsonschema.Resolved
	if resolved, err = s.Resolve(); err != nil {
		return err
	}

	if err = resolved.Validate(data); err != nil {
		return errors.Join(errors.ErrSchemaValidation, err)
	}

	return nil
}

// Returns the correct schema format for the [Schema.MimeType].
func (s *Schema) Schema() (any, error) {
	// TODO: handle other schema types if necessary
	switch s.MimeType {
	case mime.ApplicationSchemaJSON:
		return s.JSON()
	default:
		return nil, fmt.Errorf("unsupported schema type: %s", s.MimeType)
	}
}

func (s *Schema) JSON() (_ json.RawMessage, err error) {
	// TODO: cache the jsonschema-go resolved schema object on the Schema struct.
	// Check if there is any schema data on the struct. If not, fetch it from the URI.
	if s.Data == "" {
		if s.URI == "" {
			return nil, errors.ErrNoJSONSchema
		}

		// TODO: Fetch the schema from the URI.
		return nil, errors.New("remote schema fetch not implemented yet")
	}

	return json.RawMessage(s.Data), nil
}

// Object returns the schema as a map[string]any. A nil schema describes an object with
// no declared properties, which is useful for tools without parameters.
func (s *Schema) Object() (object map[string]any, err error) {
	var raw json.RawMessage

	if s == nil {
		return map[string]any{"type": "object"}, nil
	}

	if raw, err = s.JSON(); err != nil {
		return nil, err
	}

	if err = json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}

	if object == nil {
		return nil, errors.ErrInvalidJSONSchema
	}

	return object, nil
}

// Defines an input interface including the modalities, context type, and any schema
// used to validate the input context.
type Input struct {
	Modality modality.Modality `json:"modality" yaml:"modality" msg:"modality"`
	Context  mime.Type         `json:"context" yaml:"context" msg:"context"`
	Schema   *Schema           `json:"schema,omitempty" yaml:"schema,omitempty" msg:"schema,omitempty"`
}

// Defines an output interface including the modalities, and any schemas used to
// validate or construct the output (such as JSON schemas being passed to the LLM).
type Output struct {
	Modality modality.Modality `json:"modality" yaml:"modality" msg:"modality"`
	Schema   *Schema           `json:"schema,omitempty" yaml:"schema,omitempty" msg:"schema,omitempty"`
}
