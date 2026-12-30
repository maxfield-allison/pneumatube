package config

import "go.yaml.in/yaml/v3"

// Optional is a setting whose zero is a real value, so that "left out" needs a flag of its own.
// The zero Optional is a setting that was left out.
type Optional[T comparable] struct {
	Value T
	Set   bool
}

// Set returns an Optional that holds v.
func Set[T comparable](v T) Optional[T] { return Optional[T]{Value: v, Set: true} }

// Or returns o when it was set, and fallback otherwise.
func (o Optional[T]) Or(fallback Optional[T]) Optional[T] {
	if o.Set {
		return o
	}
	return fallback
}

// OrDefault returns o when it was set, and a set Optional holding def otherwise.
func (o Optional[T]) OrDefault(def T) Optional[T] { return o.Or(Set(def)) }

// UnmarshalYAML implements yaml.Unmarshaler. A key with no value (`queue_wait:`) is not passed
// here by the decoder and stays unset. A bare 0 is accepted for a duration, which the decoder
// would otherwise refuse as a number: zero is the same in every unit.
func (o *Optional[T]) UnmarshalYAML(node *yaml.Node) error {
	var value T
	if node.Kind == yaml.ScalarNode && node.Value == "0" {
		*o = Set(value)
		return nil
	}
	if err := node.Decode(&value); err != nil {
		return err
	}
	*o = Set(value)
	return nil
}
