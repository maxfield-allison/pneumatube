package catalogue

type jsonTypes uint8

const (
	jsonStringType jsonTypes = 1 << iota
	jsonInteger
	jsonFraction
	jsonBoolean
	jsonNull
	jsonObject
	jsonArray
)

func compatibleSource(shape *node, allowed jsonTypes) bool {
	provided := declaredTypes(shape) &^ jsonNull
	return provided != 0 && provided&^allowed == 0
}

// declaredTypes requires a known JSON type for each alternative. Number accepts integers,
// but an arbitrary number is not safe for an integer-only argument.
func declaredTypes(shape *node) jsonTypes {
	if shape == nil || shape.any {
		return 0
	}
	var types jsonTypes
	for _, kind := range shape.types {
		t := sourceJSONType(kind)
		if t == 0 {
			return 0
		}
		types |= t
	}
	for _, branch := range shape.union {
		t := declaredTypes(branch)
		if t == 0 {
			return 0
		}
		types |= t
	}
	if types == 0 {
		for _, value := range shape.enum {
			types |= sourceJSONType(value.kind)
		}
	}
	if types != 0 && shape.nullable {
		types |= jsonNull
	}
	return types
}

func sourceJSONType(kind string) jsonTypes {
	switch kind {
	case typeString:
		return jsonStringType
	case typeInteger:
		return jsonInteger
	case typeNumber:
		return jsonInteger | jsonFraction
	case typeBoolean:
		return jsonBoolean
	case typeNull:
		return jsonNull
	case typeObject:
		return jsonObject
	case typeArray:
		return jsonArray
	default:
		return 0
	}
}
