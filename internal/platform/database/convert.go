package database

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const canonicalTimeLayout = "2006-01-02T15:04:05.000000Z"

var timeLayouts = []string{
	canonicalTimeLayout,
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04",
	"2006-01-02",
}

var (
	uuidType = reflect.TypeOf(uuid.UUID{})
	timeType = reflect.TypeOf(time.Time{})
)

func formatTime(value time.Time) string {
	return value.UTC().Truncate(time.Microsecond).Format(canonicalTimeLayout)
}

func parseTimeRaw(raw any) (time.Time, error) {
	switch value := raw.(type) {
	case time.Time:
		return value.UTC(), nil
	case string:
		return parseTimeString(value)
	case []byte:
		return parseTimeString(string(value))
	default:
		return time.Time{}, fmt.Errorf("database: cannot convert %T to time.Time", raw)
	}
}

func parseTimeString(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	for _, layout := range timeLayouts {
		var parsed time.Time
		var err error
		if strings.Contains(layout, "Z07") || strings.Contains(layout, "-07") {
			parsed, err = time.Parse(layout, value)
		} else {
			parsed, err = time.ParseInLocation(layout, value, time.UTC)
		}
		if err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("database: cannot parse timestamp %q", value)
}

// coerceArg maps a Go value produced by the store to a libSQL driver value.
func coerceArg(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	switch typed := value.(type) {
	case uuid.UUID:
		return typed.String(), nil
	case *uuid.UUID:
		if typed == nil {
			return nil, nil
		}
		return typed.String(), nil
	case time.Time:
		return formatTime(typed), nil
	case *time.Time:
		if typed == nil {
			return nil, nil
		}
		return formatTime(*typed), nil
	case json.RawMessage:
		if typed == nil {
			return nil, nil
		}
		return string(typed), nil
	case []byte:
		if typed == nil {
			return nil, nil
		}
		return typed, nil
	case []string:
		if typed == nil {
			return nil, nil
		}
		encoded, err := json.Marshal(typed)
		if err != nil {
			return nil, fmt.Errorf("database: encode text array: %w", err)
		}
		return string(encoded), nil
	case *[]string:
		if typed == nil || *typed == nil {
			return nil, nil
		}
		encoded, err := json.Marshal(*typed)
		if err != nil {
			return nil, fmt.Errorf("database: encode text array: %w", err)
		}
		return string(encoded), nil
	case bool:
		if typed {
			return int64(1), nil
		}
		return int64(0), nil
	case *bool:
		if typed == nil {
			return nil, nil
		}
		if *typed {
			return int64(1), nil
		}
		return int64(0), nil
	case int:
		return int64(typed), nil
	case int8:
		return int64(typed), nil
	case int16:
		return int64(typed), nil
	case int32:
		return int64(typed), nil
	case int64:
		return typed, nil
	case uint:
		if uint64(typed) > uint64(^uint64(0)>>1) {
			return nil, fmt.Errorf("database: integer argument overflows int64")
		}
		return int64(typed), nil
	case uint8:
		return int64(typed), nil
	case uint16:
		return int64(typed), nil
	case uint32:
		return int64(typed), nil
	case uint64:
		if typed > uint64(^uint64(0)>>1) {
			return nil, fmt.Errorf("database: integer argument overflows int64")
		}
		return int64(typed), nil
	case float32:
		return float64(typed), nil
	case float64:
		return typed, nil
	case string:
		return typed, nil
	case *string:
		if typed == nil {
			return nil, nil
		}
		return *typed, nil
	}
	if valuer, ok := value.(driver.Valuer); ok {
		converted, err := valuer.Value()
		if err != nil {
			return nil, err
		}
		return coerceArg(converted)
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		return coerceArg(rv.Elem().Interface())
	}
	return nil, fmt.Errorf("database: unsupported argument type %T for libSQL", value)
}

// convertScan assigns raw driver values to the destination pointers used by
// store scans. It accepts the subset of database/sql destinations and adds
// uuid.UUID, time.Time and JSON text-array decoding.
func convertScan(raws []any, dest []any) error {
	if len(raws) != len(dest) {
		return fmt.Errorf("database: scan destination count %d does not match column count %d", len(dest), len(raws))
	}
	for index := range dest {
		if err := assignScan(dest[index], raws[index]); err != nil {
			return fmt.Errorf("database: column %d: %w", index+1, err)
		}
	}
	return nil
}

func assignScan(dest any, raw any) error {
	if dest == nil {
		return fmt.Errorf("scan destination is nil")
	}
	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("scan destination %T is not a non-nil pointer", dest)
	}
	if scanner, ok := dest.(sql.Scanner); ok && raw != nil {
		return scanner.Scan(raw)
	}
	target := rv.Elem()
	if raw == nil {
		switch target.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface, reflect.Func, reflect.Chan:
			target.Set(reflect.Zero(target.Type()))
			return nil
		default:
			return fmt.Errorf("cannot convert NULL to %s", target.Type())
		}
	}
	if target.Kind() == reflect.Pointer {
		element := reflect.New(target.Type().Elem())
		if err := assignScan(element.Interface(), raw); err != nil {
			return err
		}
		target.Set(element)
		return nil
	}
	if target.Type() == uuidType {
		parsed, err := parseUUIDRaw(raw)
		if err != nil {
			return err
		}
		target.Set(reflect.ValueOf(parsed))
		return nil
	}
	if target.Type() == timeType {
		parsed, err := parseTimeRaw(raw)
		if err != nil {
			return err
		}
		target.Set(reflect.ValueOf(parsed))
		return nil
	}
	if target.Kind() == reflect.Slice {
		element := target.Type().Elem()
		if element.Kind() == reflect.Uint8 {
			var bytes []byte
			switch value := raw.(type) {
			case []byte:
				bytes = append([]byte(nil), value...)
			case string:
				bytes = []byte(value)
			default:
				return fmt.Errorf("cannot convert %T to %s", raw, target.Type())
			}
			converted := reflect.ValueOf(bytes)
			if converted.Type() != target.Type() {
				converted = converted.Convert(target.Type())
			}
			target.Set(converted)
			return nil
		}
		if element.Kind() == reflect.String {
			var text string
			switch value := raw.(type) {
			case string:
				text = value
			case []byte:
				text = string(value)
			default:
				return fmt.Errorf("cannot convert %T to %s", raw, target.Type())
			}
			list := []string{}
			if strings.TrimSpace(text) != "" {
				if err := json.Unmarshal([]byte(text), &list); err != nil {
					return fmt.Errorf("decode text array: %w", err)
				}
			}
			converted := reflect.ValueOf(list)
			if converted.Type() != target.Type() {
				converted = converted.Convert(target.Type())
			}
			target.Set(converted)
			return nil
		}
		return fmt.Errorf("unsupported scan slice type %s", target.Type())
	}
	switch target.Kind() {
	case reflect.String:
		value, err := rawString(raw)
		if err != nil {
			return err
		}
		target.SetString(value)
	case reflect.Bool:
		value, err := rawBool(raw)
		if err != nil {
			return err
		}
		target.SetBool(value)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		value, err := rawInt(raw)
		if err != nil {
			return err
		}
		if target.OverflowInt(value) {
			return fmt.Errorf("value %d overflows %s", value, target.Type())
		}
		target.SetInt(value)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		value, err := rawInt(raw)
		if err != nil {
			return err
		}
		if value < 0 || target.OverflowUint(uint64(value)) {
			return fmt.Errorf("value %d overflows %s", value, target.Type())
		}
		target.SetUint(uint64(value))
	case reflect.Float32, reflect.Float64:
		value, err := rawFloat(raw)
		if err != nil {
			return err
		}
		target.SetFloat(value)
	case reflect.Interface:
		target.Set(reflect.ValueOf(raw))
	default:
		return fmt.Errorf("unsupported scan destination %s", target.Type())
	}
	return nil
}

func parseUUIDRaw(raw any) (uuid.UUID, error) {
	switch value := raw.(type) {
	case uuid.UUID:
		return value, nil
	case string:
		parsed, err := uuid.Parse(strings.TrimSpace(value))
		if err != nil {
			return uuid.Nil, fmt.Errorf("parse uuid %q: %w", value, err)
		}
		return parsed, nil
	case []byte:
		if len(value) == 16 {
			var parsed uuid.UUID
			copy(parsed[:], value)
			return parsed, nil
		}
		return parseUUIDRaw(string(value))
	default:
		return uuid.Nil, fmt.Errorf("cannot convert %T to uuid.UUID", raw)
	}
}

func rawString(raw any) (string, error) {
	switch value := raw.(type) {
	case string:
		return value, nil
	case []byte:
		return string(value), nil
	case int64:
		return strconv.FormatInt(value, 10), nil
	case float64:
		return strconv.FormatFloat(value, 'g', -1, 64), nil
	case bool:
		return strconv.FormatBool(value), nil
	case time.Time:
		return formatTime(value), nil
	default:
		return "", fmt.Errorf("cannot convert %T to string", raw)
	}
}

func rawBool(raw any) (bool, error) {
	switch value := raw.(type) {
	case bool:
		return value, nil
	case int64:
		return value != 0, nil
	case float64:
		return value != 0, nil
	case string:
		return strconv.ParseBool(strings.TrimSpace(value))
	case []byte:
		return strconv.ParseBool(strings.TrimSpace(string(value)))
	default:
		return false, fmt.Errorf("cannot convert %T to bool", raw)
	}
}

func rawInt(raw any) (int64, error) {
	switch value := raw.(type) {
	case int64:
		return value, nil
	case int:
		return int64(value), nil
	case float64:
		return int64(value), nil
	case bool:
		if value {
			return 1, nil
		}
		return 0, nil
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse integer %q: %w", value, err)
		}
		return parsed, nil
	case []byte:
		return rawInt(string(value))
	default:
		return 0, fmt.Errorf("cannot convert %T to integer", raw)
	}
}

func rawFloat(raw any) (float64, error) {
	switch value := raw.(type) {
	case float64:
		return value, nil
	case int64:
		return float64(value), nil
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return 0, fmt.Errorf("parse float %q: %w", value, err)
		}
		return parsed, nil
	case []byte:
		return rawFloat(string(value))
	default:
		return 0, fmt.Errorf("cannot convert %T to float", raw)
	}
}
