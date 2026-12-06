package api

import "regexp"

// Validator collects field errors so a client sees every problem at once.
type Validator struct {
	fields []FieldError
}

// Add records an error for field.
func (v *Validator) Add(field, message string) {
	v.fields = append(v.fields, FieldError{Field: field, Message: message})
}

// Check records an error for field unless ok is true.
func (v *Validator) Check(ok bool, field, message string) {
	if !ok {
		v.Add(field, message)
	}
}

// Valid reports whether no errors were recorded.
func (v *Validator) Valid() bool { return len(v.fields) == 0 }

// Err returns the 400 validation error, or nil if all fields are valid.
func (v *Validator) Err() error {
	if v.Valid() {
		return nil
	}
	return Validation(v.fields)
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsUUID reports whether s is a canonical textual UUID.
func IsUUID(s string) bool { return uuidRe.MatchString(s) }
