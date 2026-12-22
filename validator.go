package echofx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/go-playground/locales/en"
	ut "github.com/go-playground/universal-translator"
	"github.com/go-playground/validator/v10"
	"github.com/go-playground/validator/v10/non-standard/validators"
	entranslations "github.com/go-playground/validator/v10/translations/en"
	"github.com/uchaloop/echofx/problem"
)

// Enum describes a value accepted by the enum validation tag.
type Enum interface {
	IsValid() bool
}

type validatable interface {
	Validate() error
}

var customTags = []struct {
	tag         string
	validate    validator.Func
	translation string
}{
	{tag: "enum", validate: isEnumValid, translation: "{0} must be one of the allowed values"},
	{tag: "notblank", validate: validators.NotBlank, translation: "{0} must not be blank"},
}

var requestFieldTags = [...]string{"json", "query", "param", "header"}

// Validator checks tags, then calls Validate() error on each valid top-level
// struct or collection element. Nested fields are checked by tags only.
// Model errors retain their cause for errors.Is and custom problem rules.
// Models should treat their input as read-only.
// Field paths use the first nonempty name other than "-" from json, query,
// param or header, in that order, regardless of the binding source.
// Use consistent names or separate input types when sources differ.
type Validator struct {
	validate   *validator.Validate
	translator ut.Translator
}

// ValidationError contains stable request-facing validation failures.
type ValidationError struct {
	status int
	fields []problem.InvalidParam
	cause  error
}

// MakeValidator creates an Echo-compatible validator with the English
// translations of go-playground/validator. It registers request tag field
// names and the enum and notblank tags with their translations.
func MakeValidator() (*Validator, error) {
	validate := validator.New(validator.WithRequiredStructEnabled())
	validate.RegisterTagNameFunc(requestFieldName)

	english := en.New()
	translator, _ := ut.New(english, english).GetTranslator(english.Locale())
	if err := entranslations.RegisterDefaultTranslations(validate, translator); err != nil {
		return nil, fmt.Errorf("register English translations: %w", err)
	}

	for _, custom := range customTags {
		if err := validate.RegisterValidation(custom.tag, custom.validate); err != nil {
			return nil, fmt.Errorf("register %s validation: %w", custom.tag, err)
		}

		if err := validate.RegisterTranslation(
			custom.tag,
			translator,
			func(trans ut.Translator) error {
				return trans.Add(custom.tag, custom.translation, false)
			},
			translateField,
		); err != nil {
			return nil, fmt.Errorf("register %s translation: %w", custom.tag, err)
		}
	}

	return &Validator{validate: validate, translator: translator}, nil
}

func makeValidationError(
	prefix string,
	errs validator.ValidationErrors,
	trans ut.Translator,
) *ValidationError {
	fields := make([]problem.InvalidParam, len(errs))
	for index, field := range errs {
		fields[index] = problem.InvalidParam{
			Path:    strings.TrimPrefix(field.Namespace(), prefix),
			Code:    field.Tag(),
			Message: validationMessage(field, trans),
		}
	}

	return &ValidationError{fields: fields, cause: errs}
}

// Validate applies struct tags to objects and indexes failures in arrays and slices.
// Maps and scalar values have no struct tags. Use a custom Echo validator for their rules.
func (v *Validator) Validate(value any) error {
	return v.ValidateCtx(context.Background(), value)
}

// ValidateCtx forwards the request context to validation rules, including those
// applied to individual elements of arrays and slices.
func (v *Validator) ValidateCtx(ctx context.Context, value any) error {
	if v == nil || v.validate == nil {
		return errors.New("validator is nil")
	}

	return v.validateValue(ctx, reflect.ValueOf(value))
}

// GoPlayground returns the underlying validator for application-specific
// validation registrations. Register rules before serving concurrent requests.
func (v *Validator) GoPlayground() *validator.Validate {
	if v == nil {
		return nil
	}

	return v.validate
}

// Translator returns the English translator for registering validation messages
// with GoPlayground().RegisterTranslation.
// In the RegisterTranslation callback, pass override=true to the translator's
// Add method to replace an existing translation, including a built-in one.
// Use override=false for new keys so duplicate registrations return an error.
// Complete registration before serving concurrent requests.
func (v *Validator) Translator() ut.Translator {
	if v == nil {
		return nil
	}

	return v.translator
}

func (v *Validator) validateValue(ctx context.Context, rv reflect.Value) error {
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		return v.validateItems(ctx, rv)
	case reflect.Struct:
		if rv.CanAddr() {
			rv = rv.Addr()
		} else if reflect.PointerTo(rv.Type()).Implements(reflect.TypeFor[validatable]()) {
			ptr := reflect.New(rv.Type())
			ptr.Elem().Set(rv)
			rv = ptr
		}

		return v.validateStruct(ctx, rv.Interface())
	default:
		return nil
	}
}

func (v *Validator) validateItems(ctx context.Context, items reflect.Value) error {
	switch items.Type().Elem().Kind() {
	case reflect.Struct, reflect.Pointer, reflect.Slice, reflect.Array, reflect.Interface:
	default:
		return nil
	}
	var (
		fields []problem.InvalidParam
		causes []error
	)

	for i := 0; i < items.Len(); i++ {
		item := items.Index(i)
		if item.Kind() == reflect.Interface {
			item = item.Elem()
		}
		err := v.validateValue(ctx, item)
		if err == nil {
			continue
		}
		invalid, ok := errors.AsType[*ValidationError](err)
		if !ok {
			return err
		}
		for _, field := range invalid.fields {
			switch {
			case len(field.Path) == 0:
				field.Path = fmt.Sprintf("[%d]", i)
			case strings.HasPrefix(field.Path, "["):
				field.Path = fmt.Sprintf("[%d]%s", i, field.Path)
			default:
				field.Path = fmt.Sprintf("[%d].%s", i, field.Path)
			}
			fields = append(fields, field)
		}
		causes = append(causes, err)
	}
	if len(fields) == 0 {
		return nil
	}

	return &ValidationError{fields: fields, cause: errors.Join(causes...)}
}

func (v *Validator) validateStruct(ctx context.Context, value any) error {
	if err := v.validate.StructCtx(ctx, value); err != nil {
		validationErrors, ok := errors.AsType[validator.ValidationErrors](err)
		if !ok {
			return fmt.Errorf("validate structure: %w", err)
		}

		var prefix string

		if name := reflect.Indirect(reflect.ValueOf(value)).Type().Name(); len(name) != 0 {
			prefix = name + "."
		}

		return makeValidationError(prefix, validationErrors, v.translator)
	}

	model, ok := value.(validatable)
	if !ok {
		return nil
	}

	if err := model.Validate(); err != nil {
		return &ValidationError{
			fields: []problem.InvalidParam{{Code: "invalid", Message: "Value is invalid"}},
			cause:  err,
		}
	}

	return nil
}

// Error summarizes the failure without including rejected values.
func (e *ValidationError) Error() string {
	if e == nil {
		return "validation failed"
	}

	return fmt.Sprintf("validation failed for %d field(s)", len(e.fields))
}

// Unwrap returns the underlying tag or model validation error.
func (e *ValidationError) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.cause
}

// InvalidFields returns a copy of the failed fields.
func (e *ValidationError) InvalidFields() []problem.InvalidParam {
	if e == nil {
		return nil
	}

	return slices.Clone(e.fields)
}

// StatusCode distinguishes invalid path, query and header parameters from invalid bodies.
func (e *ValidationError) StatusCode() int {
	if e == nil {
		return 0
	}
	if e.status != 0 {
		return e.status
	}

	return http.StatusUnprocessableEntity
}

func validationMessage(fe validator.FieldError, trans ut.Translator) string {
	if message := fe.Translate(trans); message != fe.Error() {
		return message
	}

	return fe.Field() + " is invalid"
}

func requestFieldName(field reflect.StructField) string {
	for _, tag := range requestFieldTags {
		name, _, _ := strings.Cut(field.Tag.Get(tag), ",")
		if len(name) != 0 && name != "-" {
			return name
		}
	}

	return field.Name
}

func isEnumValid(fl validator.FieldLevel) bool {
	value, ok := fl.Field().Interface().(Enum)

	return ok && value.IsValid()
}

func translateField(trans ut.Translator, fe validator.FieldError) string {
	message, err := trans.T(fe.Tag(), fe.Field())
	if err != nil {
		return fe.Error()
	}

	return message
}
