// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package go2star converts Go values to [starlark.Value].
package go2star

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	starlarktime "go.starlark.net/lib/time"
	"go.starlark.net/starlark"
)

const maxDepth = 64

var timeType = reflect.TypeFor[time.Time]()

type visitKey struct {
	ptr    uintptr
	typ    reflect.Type
	length int // slices sharing the same start may contain different elements
}

// To converts Go booleans, strings, numbers, times, slices, maps, and structs
// to Starlark values.
// It passes through existing [starlark.Value] values, follows pointers,
// and converts nil to None.
// Integral floats in the int64 range become Starlark integers.
//
// Structs become dictionaries of exported fields.
// The starlark tag takes precedence over the json tag and the Go field name.
// Fields tagged with "-" are skipped.
func To(val any) (starlark.Value, error) {
	return to(val, make(map[visitKey]bool), 0)
}

func to(val any, seen map[visitKey]bool, depth int) (starlark.Value, error) {
	if depth > maxDepth {
		return nil, errors.New("value exceeds maximum nesting depth")
	}

	switch v := val.(type) {
	case nil:
		return starlark.None, nil
	case starlark.Value:
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			return starlark.None, nil
		}
		return v, nil
	case time.Time:
		return starlarktime.Time(v), nil
	}

	rv := reflect.ValueOf(val)
	if rv.Type().ConvertibleTo(timeType) && rv.Kind() == reflect.Struct {
		return starlarktime.Time(rv.Convert(timeType).Interface().(time.Time)), nil
	}

	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return starlark.None, nil
		}
		key := visitKey{ptr: rv.Pointer(), typ: rv.Type()}
		if seen[key] {
			return nil, fmt.Errorf("cannot convert cyclic value of type %T", val)
		}
		seen[key] = true
		defer delete(seen, key)
		return to(rv.Elem().Interface(), seen, depth+1)
	case reflect.Bool:
		return starlark.Bool(rv.Bool()), nil
	case reflect.String:
		return starlark.String(rv.String()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return starlark.MakeInt64(rv.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return starlark.MakeUint64(rv.Uint()), nil
	case reflect.Float32, reflect.Float64:
		fl := rv.Float()
		if canBeInt(fl) {
			return starlark.MakeInt64(int64(fl)), nil
		}
		return starlark.Float(fl), nil
	case reflect.Slice:
		if rv.Len() > 0 {
			key := visitKey{ptr: rv.Pointer(), typ: rv.Type(), length: rv.Len()}
			if seen[key] {
				return nil, fmt.Errorf("cannot convert cyclic slice of type %T", val)
			}
			seen[key] = true
			defer delete(seen, key)
		}
		list := make([]starlark.Value, rv.Len())
		for i := range rv.Len() {
			conv, err := to(rv.Index(i).Interface(), seen, depth+1)
			if err != nil {
				return nil, err
			}
			list[i] = conv
		}
		return starlark.NewList(list), nil
	case reflect.Map:
		if !rv.IsNil() {
			key := visitKey{ptr: rv.Pointer(), typ: rv.Type()}
			if seen[key] {
				return nil, fmt.Errorf("cannot convert cyclic map of type %T", val)
			}
			seen[key] = true
			defer delete(seen, key)
		}
		return mapToDict(rv, seen, depth)
	case reflect.Struct:
		return structToDict(rv, seen, depth)
	default:
		return nil, fmt.Errorf("unsupported Go type: %T", val)
	}
}

func structToDict(rv reflect.Value, seen map[visitKey]bool, depth int) (starlark.Value, error) {
	dict := starlark.NewDict(rv.NumField())
	t := rv.Type()

	for i := range rv.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}

		fieldName, skip := structFieldName(field)
		if skip {
			continue
		}

		value, err := to(rv.Field(i).Interface(), seen, depth+1)
		if err != nil {
			return nil, fmt.Errorf("convert field %q: %w", fieldName, err)
		}
		_ = dict.SetKey(starlark.String(fieldName), value)
	}

	return dict, nil
}

func structFieldName(field reflect.StructField) (name string, skip bool) {
	for _, key := range []string{"starlark", "json"} {
		tag, ok := field.Tag.Lookup(key)
		if !ok {
			continue
		}
		if tag == "-" {
			return "", true
		}
		tagName, _, _ := strings.Cut(tag, ",")
		if tagName != "" {
			return tagName, false
		}
		return field.Name, false
	}
	return field.Name, false
}

func canBeInt(f float64) bool {
	// The upper bound is exclusive because float64 rounds MaxInt64 up to 2⁶³.
	return f >= math.MinInt64 && f < -float64(math.MinInt64) && f == math.Trunc(f)
}

func mapToDict(rv reflect.Value, seen map[visitKey]bool, depth int) (starlark.Value, error) {
	dict := starlark.NewDict(rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		key, err := to(iter.Key().Interface(), seen, depth+1)
		if err != nil {
			return nil, fmt.Errorf("convert map key: %w", err)
		}

		val, err := to(iter.Value().Interface(), seen, depth+1)
		if err != nil {
			return nil, fmt.Errorf("convert map value: %w", err)
		}

		if err := dict.SetKey(key, val); err != nil {
			return nil, fmt.Errorf("set map key: %w", err)
		}
	}

	return dict, nil
}
