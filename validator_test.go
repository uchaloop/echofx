package echofx_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	ut "github.com/go-playground/universal-translator"
	"github.com/go-playground/validator/v10"
	"github.com/uchaloop/echofx"
	"github.com/uchaloop/echofx/problem"
)

var errModel = errors.New("private model details")

type PageQuery struct {
	Page int `query:"page" validate:"min=1"`
}

type author struct {
	Name string `json:"name" validate:"required"`
}

type requestPaths struct {
	PageQuery
	Author author   `json:"author"`
	Items  []author `json:"items" validate:"dive"`
}

type publicationStatus string

type validationEnvelope[T any] struct {
	Data T `json:"data"`
}

type checkedInput struct {
	Count int `json:"count" validate:"gte=0"`
}

type pointerInput struct{}

func makeValidator(t *testing.T) *echofx.Validator {
	t.Helper()

	requestValidator, err := echofx.MakeValidator()
	if err != nil {
		t.Fatalf("MakeValidator: %v", err)
	}

	return requestValidator
}

func TestValidatorUsesNativeTranslations(t *testing.T) {
	t.Parallel()

	err := makeValidator(t).Validate(&struct {
		Title  string            `json:"title" validate:"required"`
		Name   string            `json:"name" validate:"max=3"`
		Tags   []string          `json:"tags" validate:"min=2"`
		Status publicationStatus `json:"status" validate:"enum"`
	}{Name: "long", Tags: []string{"one"}, Status: "archived"})

	assertInvalidFields(
		t,
		err,
		problem.InvalidParam{Path: "title", Code: "required", Message: "title is a required field"},
		problem.InvalidParam{Path: "name", Code: "max", Message: "name must be a maximum of 3 characters in length"},
		problem.InvalidParam{Path: "tags", Code: "min", Message: "tags must contain at least 2 items"},
		problem.InvalidParam{Path: "status", Code: "enum", Message: "status must be one of the allowed values"},
	)
}

func TestValidatorReportsRequestPaths(t *testing.T) {
	t.Parallel()

	err := makeValidator(t).Validate(&requestPaths{Items: []author{{Name: "Ada"}, {}}})

	assertInvalidFields(
		t,
		err,
		problem.InvalidParam{Path: "PageQuery.page", Code: "min", Message: "page must be 1 or greater"},
		problem.InvalidParam{Path: "author.name", Code: "required", Message: "name is a required field"},
		problem.InvalidParam{Path: "items[1].name", Code: "required", Message: "name is a required field"},
	)
}

func TestValidatorNotBlankFollowsNativeImplementation(t *testing.T) {
	t.Parallel()

	requestValidator := makeValidator(t)
	err := requestValidator.Validate(&struct {
		Title string `json:"title" validate:"notblank"`
	}{Title: "   "})

	assertInvalidFields(
		t,
		err,
		problem.InvalidParam{
			Path:    "title",
			Code:    "notblank",
			Message: "title must not be blank",
		},
	)

	type (
		text struct {
			V string `validate:"notblank"`
		}
		list struct {
			V []string `validate:"notblank"`
		}
		number struct {
			V int `validate:"notblank"`
		}
	)

	tests := []struct {
		name    string
		value   any
		isValid bool
	}{
		{name: "separators only", value: &text{V: "\x1c "}},
		{name: "text", value: &text{V: "text"}, isValid: true},
		{name: "empty slice", value: &list{V: []string{}}},
		{name: "non-empty slice", value: &list{V: []string{"a"}}, isValid: true},
		{name: "non-zero number", value: &number{V: 5}, isValid: true},
	}

	for _, tt := range tests {
		if isValid := requestValidator.Validate(tt.value) == nil; isValid != tt.isValid {
			t.Errorf("%s: valid = %v, want %v", tt.name, isValid, tt.isValid)
		}
	}
}

func TestValidatorHidesInternalsOfUntranslatedTag(t *testing.T) {
	t.Parallel()

	requestValidator := makeValidator(t)
	if err := requestValidator.GoPlayground().RegisterValidation(
		"even",
		func(fl validator.FieldLevel) bool {
			return fl.Field().Int()%2 == 0
		},
	); err != nil {
		t.Fatalf("register validation: %v", err)
	}

	err := requestValidator.Validate(&struct {
		Count int `json:"count" validate:"even"`
	}{Count: 3})

	assertInvalidFields(t, err, problem.InvalidParam{Path: "count", Code: "even", Message: "count is invalid"})
}

func TestValidatorAcceptsApplicationTranslations(t *testing.T) {
	t.Parallel()

	requestValidator := makeValidator(t)
	validate, translator := requestValidator.GoPlayground(), requestValidator.Translator()
	if err := validate.RegisterValidation(
		"even",
		func(fl validator.FieldLevel) bool {
			return fl.Field().Int()%2 == 0
		},
	); err != nil {
		t.Fatalf("register validation: %v", err)
	}

	if err := validate.RegisterTranslation(
		"even",
		translator,
		func(trans ut.Translator) error {
			return trans.Add("even", "{0} must be even", false)
		},
		func(trans ut.Translator, fe validator.FieldError) string {
			message, _ := trans.T("even", fe.Field())

			return message
		},
	); err != nil {
		t.Fatalf("register translation: %v", err)
	}

	err := requestValidator.Validate(&struct {
		Count int `json:"count" validate:"even"`
	}{Count: 3})

	assertInvalidFields(t, err, problem.InvalidParam{Path: "count", Code: "even", Message: "count must be even"})
}

func assertInvalidFields(t *testing.T, err error, want ...problem.InvalidParam) {
	t.Helper()

	validationErr, ok := errors.AsType[*echofx.ValidationError](err)
	if !ok {
		t.Fatalf("error = %v, want *echofx.ValidationError", err)
	}

	got := validationErr.InvalidFields()
	if !slices.Equal(got, want) {
		t.Fatalf("invalid fields = %+v, want %+v", got, want)
	}

	for _, field := range got {
		if strings.Contains(field.Message, "Key:") {
			t.Fatalf("message exposes validator internals: %q", field.Message)
		}
	}
}

func (s publicationStatus) IsValid() bool {
	return s == "draft" || s == "published"
}

func TestValidationNamespaces(t *testing.T) {
	type item struct {
		Name string `json:"name" validate:"required"`
	}
	type named struct {
		PageQuery `json:"pagination"`
	}
	type embedded struct {
		*PageQuery
	}
	type batch struct {
		Items [][]named `json:"items" validate:"dive,dive"`
	}

	v := makeValidator(t)

	tests := []struct {
		name  string
		value any
		paths []string
	}{
		{name: "embedded pointer", value: &embedded{PageQuery: &PageQuery{}}, paths: []string{"PageQuery.page"}},
		{name: "named embedding", value: named{}, paths: []string{"pagination.page"}},
		{
			name: "unnamed root",
			value: &struct {
				Data author `json:"data"`
			}{},
			paths: []string{"data.name"},
		},
		{name: "generic root", value: &validationEnvelope[author]{}, paths: []string{"data.name"}},
		{
			name: "multidimensional",
			value: batch{
				Items: [][]named{{{}}},
			},
			paths: []string{"items[0][0].pagination.page"},
		},
		{name: "slice", value: []item{{}, {Name: "ok"}, {}}, paths: []string{"[0].name", "[2].name"}},
		{name: "array", value: [2]item{{Name: "ok"}, {}}, paths: []string{"[1].name"}},
		{name: "nullable", value: []*item{nil, {}}, paths: []string{"[1].name"}},
		{name: "mixed", value: []any{nil, 42, item{}, &item{}}, paths: []string{"[2].name", "[3].name"}},
		{name: "nested", value: [][]item{{{}}, {{Name: "ok"}}}, paths: []string{"[0][0].name"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.Validate(tt.value)
			invalid, ok := errors.AsType[*echofx.ValidationError](err)
			if !ok {
				t.Fatalf("expected validation error, got %v", err)
			}
			var paths []string

			for _, f := range invalid.InvalidFields() {
				paths = append(paths, f.Path)
			}
			if !slices.Equal(paths, tt.paths) {
				t.Fatalf("paths %v, want %v", paths, tt.paths)
			}
		})
	}
}

func TestCollectionCustomRule(t *testing.T) {
	type item struct {
		Name string `validate:"customname"`
	}
	v := makeValidator(t)
	isValidName := func(fl validator.FieldLevel) bool { return fl.Field().String() == "ok" }
	if err := v.GoPlayground().RegisterValidation("customname", isValidName); err != nil {
		t.Fatal(err)
	}
	if err := v.Validate([]item{{Name: "ok"}}); err != nil {
		t.Fatal(err)
	}
	if err := v.Validate([]item{{Name: "bad"}}); err == nil {
		t.Fatal("custom rule was skipped")
	}
}

func (m checkedInput) Validate() error {
	if m.Count < 1 {
		return errModel
	}

	return nil
}

func (*pointerInput) Validate() error { return errModel }

func TestModelValidation(t *testing.T) {
	v := makeValidator(t)

	tests := []struct {
		name         string
		value        any
		paths        []string
		isModelError bool
	}{
		{name: "valid", value: checkedInput{Count: 1}},
		{name: "tags first", value: checkedInput{Count: -1}, paths: []string{"count"}},
		{name: "value method", value: checkedInput{}, paths: []string{""}, isModelError: true},
		{name: "pointer method", value: &pointerInput{}, paths: []string{""}, isModelError: true},
		{name: "pointer method on value", value: pointerInput{}, paths: []string{""}, isModelError: true},
		{name: "nested fields use tags only", value: struct{ Child checkedInput }{}},
		{
			name:         "mixed failures",
			value:        []*checkedInput{nil, {Count: -1}, {}, {Count: 1}, {}},
			paths:        []string{"[1].count", "[2]", "[4]"},
			isModelError: true,
		},
		{
			name:         "array",
			value:        [2]pointerInput{},
			paths:        []string{"[0]", "[1]"},
			isModelError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.Validate(tt.value)
			if errors.Is(err, errModel) != tt.isModelError {
				t.Fatalf("unexpected model error chain: %v", err)
			}
			if len(tt.paths) == 0 {
				if err != nil {
					t.Fatal(err)
				}

				return
			}

			invalid, ok := errors.AsType[*echofx.ValidationError](err)
			if !ok {
				t.Fatalf("expected validation error, got %v", err)
			}

			var paths []string

			for _, field := range invalid.InvalidFields() {
				paths = append(paths, field.Path)
			}
			if !slices.Equal(paths, tt.paths) {
				t.Fatalf("got %v, want %v", paths, tt.paths)
			}
		})
	}
}

func TestValidationErrorMessage(t *testing.T) {
	var empty *echofx.ValidationError

	if empty.Error() != "validation failed" || empty.StatusCode() != 0 || empty.Unwrap() != nil ||
		empty.InvalidFields() != nil {
		t.Fatal("unexpected nil validation error")
	}

	err := makeValidator(t).Validate([]pointerInput{{}, {}})
	invalid, ok := errors.AsType[*echofx.ValidationError](err)
	if !ok || !errors.Is(err, errModel) || invalid.Error() != "validation failed for 2 field(s)" {
		t.Fatalf("unexpected validation error: %v", err)
	}
	fields := invalid.InvalidFields()
	if len(fields) != 2 {
		t.Fatal(fields)
	}
	fields[0].Path = "changed"
	if invalid.InvalidFields()[0].Path != "[0]" {
		t.Fatal("caller mutated validation fields")
	}
}
