package core

import (
	"crypto/rand"
	"fmt"
	"reflect"
)

// NewID generates a random unique identifier.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// DeepCopyValue takes ownership of JSON-shaped data, including typed containers,
// raw bytes and exported struct fields. Opaque struct state is treated as immutable.
func DeepCopyValue(value any) any {
	if value == nil {
		return nil
	}
	return copyValue(reflect.ValueOf(value), make(map[copyVisit]reflect.Value)).Interface()
}

type copyVisit struct {
	address   uintptr
	valueType reflect.Type
	length    int
}

func copyValue(value reflect.Value, visited map[copyVisit]reflect.Value) reflect.Value {
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return value
		}
		result := reflect.New(value.Type()).Elem()
		result.Set(copyValue(value.Elem(), visited))
		return result
	case reflect.Map, reflect.Slice, reflect.Pointer:
		if value.IsNil() {
			return value
		}
		key := copyVisit{address: value.Pointer(), valueType: value.Type()}
		if value.Kind() == reflect.Slice {
			key.length = value.Len()
		}
		if result, ok := visited[key]; ok {
			return result
		}
		switch value.Kind() {
		case reflect.Map:
			result := reflect.MakeMapWithSize(value.Type(), value.Len())
			visited[key] = result
			for entry := value.MapRange(); entry.Next(); {
				result.SetMapIndex(entry.Key(), copyValue(entry.Value(), visited))
			}
			return result
		case reflect.Slice:
			result := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
			visited[key] = result
			if value.Type().Elem().Kind() == reflect.Uint8 {
				reflect.Copy(result, value)
				return result
			}
			for i := 0; i < value.Len(); i++ {
				result.Index(i).Set(copyValue(value.Index(i), visited))
			}
			return result
		default:
			result := reflect.New(value.Type().Elem())
			if result.Type() != value.Type() {
				result = result.Convert(value.Type())
			}
			visited[key] = result
			result.Elem().Set(copyValue(value.Elem(), visited))
			return result
		}
	case reflect.Array:
		result := reflect.New(value.Type()).Elem()
		for i := 0; i < value.Len(); i++ {
			result.Index(i).Set(copyValue(value.Index(i), visited))
		}
		return result
	case reflect.Struct:
		result := reflect.New(value.Type()).Elem()
		result.Set(value)
		for i := 0; i < value.NumField(); i++ {
			if result.Field(i).CanSet() {
				result.Field(i).Set(copyValue(value.Field(i), visited))
			}
		}
		return result
	default:
		return value
	}
}

func DeepCopyMap(value map[string]any) map[string]any {
	return DeepCopyValue(value).(map[string]any)
}

func DeepCopySlice(value []any) []any {
	return DeepCopyValue(value).([]any)
}

// DeepCopyStringSlice copies a slice of strings.
func DeepCopyStringSlice(s []string) []string {
	if s == nil {
		return nil
	}
	cp := make([]string, len(s))
	copy(cp, s)
	return cp
}

// DeepCopyStringMap copies a map of strings.
func DeepCopyStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	cp := make(map[string]string, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}
