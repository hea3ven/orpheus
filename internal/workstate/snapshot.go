package workstate

import (
	"reflect"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
)

// The work model is a tree of public fields and closed alternatives. Mirror
// its shape (including nil vs empty) without serializing it. Times represent
// instants, not process-local monotonic readings or location pointers.
func clone(s work.State) work.State {
	return cloneValue(reflect.ValueOf(s)).Interface().(work.State)
}

func cloneValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
	}
	switch v.Kind() {
	case reflect.Interface:
		return cloneValue(v.Elem())
	case reflect.Pointer:
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(cloneValue(v.Elem()))
		return out
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return reflect.ValueOf(v.Interface().(time.Time).UTC())
		}
		out := reflect.New(v.Type()).Elem()
		for i := range v.NumField() {
			out.Field(i).Set(cloneValue(v.Field(i)))
		}
		return out
	case reflect.Slice:
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(cloneValue(v.Index(i)))
		}
		return out
	case reflect.Map:
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), cloneValue(it.Value()))
		}
		return out
	default:
		// Scalars and the publication consent digest ([32]byte).
		return v
	}
}
