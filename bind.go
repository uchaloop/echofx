package echofx

import (
	"encoding"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/labstack/echo/v5"
	"github.com/uchaloop/echofx/problem"
)

type idInteger interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// BindSource identifies the request source that could not be decoded.
type BindSource string

const (
	BindSourcePath   BindSource = "path"
	BindSourceQuery  BindSource = "query"
	BindSourceHeader BindSource = "header"
)

// BindError describes a failed Echo binding operation. Param.Path is empty
// when the field is unknown. Custom decoders and ambiguous fields receive a
// generic format message. Unwrap preserves the original error for diagnostics.
type BindError struct {
	Source BindSource
	Param  problem.InvalidParam
	cause  error
}

func makeBindError(value reflect.Value, source BindSource, err error) *BindError {
	bindErr := &BindError{Source: source, cause: err}

	cause := errors.Unwrap(err)
	if cause == nil {
		return bindErr
	}

	name, _, ok := strings.Cut(cause.Error(), ": ")
	if !ok || len(name) == 0 {
		return bindErr
	}

	tag := string(source)
	if source == BindSourcePath {
		tag = "param"
	}

	var match reflect.Type

	isUnique := findUniqueBindField(value, tag, name, &match)
	if match == nil {
		return bindErr
	}
	if !isUnique {
		match = nil
	}
	bindErr.Param = problem.InvalidParam{Path: name, Code: "type", Message: name + " " + typeRequirement(match)}

	return bindErr
}

func makeQueryBindError(key, code, requirement string, cause error) error {
	return &BindError{
		Source: BindSourceQuery,
		Param:  problem.InvalidParam{Path: key, Code: code, Message: key + " " + requirement},
		cause:  cause,
	}
}

// Error includes the original diagnostic when available. It may contain private input.
func (e *BindError) Error() string {
	if e == nil {
		return "bind request values"
	}

	if e.cause == nil {
		return fmt.Sprintf("bind %s values", e.Source)
	}

	return fmt.Sprintf("bind %s values: %v", e.Source, e.cause)
}

// StatusCode reports a malformed request parameter.
func (e *BindError) StatusCode() int {
	if e == nil {
		return 0
	}

	return http.StatusBadRequest
}

// Unwrap returns the error produced by Echo's binder.
func (e *BindError) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.cause
}

// BindID reads the id path parameter using [BindPath] and the gt=0 validation tag.
// Use h.Custom(echofx.BindID[int64]) for routes with a positive integer :id.
// Named integer types retain Echo's custom decoding behavior.
func BindID[T idInteger](c *echo.Context) (T, error) {
	type params struct {
		ID T `param:"id" validate:"gt=0"`
	}

	p, err := BindPath[params](c)
	if err != nil {
		return 0, err
	}

	return p.ID, nil
}

// BindPath binds path parameters into T and validates *T through
// the validator configured on the Echo application.
func BindPath[T any](ctx *echo.Context) (T, error) {
	return bindAndValidate[T](ctx, BindSourcePath, echo.BindPathValues)
}

// BindQuery binds query parameters into T and validates *T through
// the validator configured on the Echo application. It does not bind path or
// body values.
func BindQuery[T any](ctx *echo.Context) (T, error) {
	return bindAndValidate[T](ctx, BindSourceQuery, echo.BindQueryParams)
}

// BindHeaders binds request headers into T and validates *T through
// the validator configured on the Echo application.
func BindHeaders[T any](ctx *echo.Context) (T, error) {
	return bindAndValidate[T](ctx, BindSourceHeader, echo.BindHeaders)
}

func bindAndValidate[T any](
	ctx *echo.Context,
	source BindSource,
	bind func(*echo.Context, any) error,
) (T, error) {
	var value T

	if err := bind(ctx, &value); err != nil {
		if len(source) == 0 {
			return value, err
		}

		return value, makeBindError(reflect.ValueOf(&value).Elem(), source, err)
	}

	if err := ctx.ValidateCtx(&value); err != nil {
		if len(source) == 0 {
			return value, err
		}
		if validation, ok := errors.AsType[*ValidationError](err); ok && validation != nil {
			return value, &ValidationError{status: http.StatusBadRequest, fields: validation.fields, cause: err}
		}

		return value, err
	}

	return value, nil
}

func findUniqueBindField(value reflect.Value, tag, name string, match *reflect.Type) bool {
	if value.Kind() != reflect.Struct {
		return true
	}

	typ := value.Type()
	for index := range value.NumField() {
		field := value.Field(index)
		if !field.CanSet() {
			continue
		}

		key := typ.Field(index).Tag.Get(tag)
		if key == name {
			if *match != nil {
				return false
			}
			*match = field.Type()
			continue
		}
		if len(key) != 0 || field.Kind() != reflect.Struct {
			continue
		}
		if _, ok := field.Addr().Interface().(echo.BindUnmarshaler); ok {
			continue
		}
		if !findUniqueBindField(field, tag, name, match) {
			return false
		}
	}

	return true
}

func typeRequirement(target reflect.Type) string {
	const invalid = "has an invalid format"

	if target == nil {
		return invalid
	}

	target = indirectType(target)
	if hasCustomDecoder(target, true) {
		return invalid
	}
	if target.Kind() == reflect.Slice {
		target = indirectType(target.Elem())
		if hasCustomDecoder(target, false) {
			return invalid
		}
	}

	switch target.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "must be an integer"
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "must be a non-negative integer"
	case reflect.Float32, reflect.Float64:
		return "must be a number"
	case reflect.Bool:
		return "must be a boolean"
	case reflect.String:
		return "must be a string"
	case reflect.Slice, reflect.Array:
		return "must be an array"
	case reflect.Map, reflect.Struct:
		return "must be an object"
	default:
		return invalid
	}
}

func hasCustomDecoder(typ reflect.Type, isField bool) bool {
	switch reflect.Zero(reflect.PointerTo(typ)).Interface().(type) {
	case echo.BindUnmarshaler, encoding.TextUnmarshaler:
		return true
	case interface{ UnmarshalParams([]string) error }:
		return isField
	}

	return false
}

func indirectType(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	return typ
}
