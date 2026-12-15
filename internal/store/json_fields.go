package store

import (
	"encoding/json"
	"fmt"
)

type jsonField struct {
	data []byte
	dest any
}

func encodeJSONFields(values ...any) ([][]byte, error) {
	fields := make([][]byte, len(values))
	for i, value := range values {
		field, err := encodeJSONField(value)
		if err != nil {
			return nil, fmt.Errorf("encode JSON field %d: %w", i+1, err)
		}
		fields[i] = field
	}
	return fields, nil
}

func encodeJSONField(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return data, nil
}

func decodeJSONFields(fields ...jsonField) error {
	for i, field := range fields {
		if len(field.data) == 0 {
			continue
		}
		if err := json.Unmarshal(field.data, field.dest); err != nil {
			return fmt.Errorf("%w: decode stored JSON field %d: %w", ErrUnavailable, i+1, err)
		}
	}
	return nil
}
