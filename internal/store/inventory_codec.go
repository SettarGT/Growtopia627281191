package store

import "encoding/json"

// encodeInventoryJSON serializes item stacks as {"<itemID>":count,...}.
func encodeInventoryJSON(inv map[byte]uint16) (string, error) {
	if len(inv) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(inv)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// decodeInventoryJSON parses item stacks; returns nil for empty input.
func decodeInventoryJSON(raw string) (map[byte]uint16, error) {
	if raw == "" || raw == "{}" || raw == "null" {
		return nil, nil
	}
	var inv map[byte]uint16
	if err := json.Unmarshal([]byte(raw), &inv); err != nil {
		return nil, err
	}
	if len(inv) == 0 {
		return nil, nil
	}
	return inv, nil
}
