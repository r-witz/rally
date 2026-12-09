package rally

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

var (
	timeType            = reflect.TypeFor[time.Time]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	jsonMarshalerType   = reflect.TypeFor[json.Marshaler]()
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	jsonNumberType      = reflect.TypeFor[json.Number]()
)

type kind uint8

const (
	kindString kind = iota + 1
	kindBool
	kindInt
	kindUint
	kindFloat
	kindText
	kindPointer
	kindSlice
	kindMap
	kindStruct
)

func kindOf(t reflect.Type) kind {
	if t == jsonNumberType {
		panic(errors.New("rally: json.Number is not supported: use an integer, a float64, or a string with a pattern"))
	}
	pt := reflect.PointerTo(t)
	if t != timeType && (pt.Implements(jsonMarshalerType) || pt.Implements(jsonUnmarshalerType)) {
		panic(fmt.Errorf("rally: %s has custom JSON methods (MarshalJSON, UnmarshalJSON), which are not supported: "+
			"implement encoding.TextMarshaler and encoding.TextUnmarshaler to read and write it as a string", t))
	}
	if isText(t) {
		if t.Kind() == reflect.Struct && t.NumField() > 1 {
			for i := range t.NumField() {
				if f := t.Field(i); f.Anonymous && isText(deref(f.Type)) {
					panic(fmt.Errorf("rally: %s embeds %s, whose text methods make all of %s read and written as a string, so its other fields are ignored: give the embedded field a name", t, f.Type, t))
				}
			}
		}
		return kindText
	}
	switch t.Kind() {
	case reflect.String:
		return kindString
	case reflect.Bool:
		return kindBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return kindInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return kindUint
	case reflect.Float32, reflect.Float64:
		return kindFloat
	case reflect.Pointer:
		if t.Elem().Kind() == reflect.Pointer {
			panic(fmt.Errorf("rally: pointers to pointers such as %s are not supported", t))
		}
		return kindPointer
	case reflect.Slice:
		checkNotRecursive(t)
		if kindOf(t.Elem()) == kindUint && t.Elem().Kind() == reflect.Uint8 {
			panic(fmt.Errorf("rally: %s is not supported (encoding/json writes it in base64): use a string", t))
		}
		return kindSlice
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			panic(fmt.Errorf("rally: map keys must be strings, got %s", t))
		}
		if isText(t.Key()) {
			panic(fmt.Errorf("rally: map keys must be plain strings: the text methods of %s would not be used in %s", t.Key(), t))
		}
		checkNotRecursive(t)
		return kindMap
	case reflect.Struct:
		return kindStruct
	case reflect.Interface:
		panic(fmt.Errorf("rally: interface types such as %s are not supported: the schema of the value would be unknown", t))
	case reflect.Array:
		panic(fmt.Errorf("rally: arrays such as %s are not supported: use a slice", t))
	}
	panic(fmt.Errorf("rally: %s is not supported", t))
}

func isText(t reflect.Type) bool {
	pt := reflect.PointerTo(t)
	return pt.Implements(textMarshalerType) || pt.Implements(textUnmarshalerType)
}

func checkNotRecursive(t reflect.Type) {
	var seen []reflect.Type
	for e := t; (e.Kind() == reflect.Pointer || e.Kind() == reflect.Slice || e.Kind() == reflect.Map) && (e == t || !isText(e)); e = e.Elem() {
		if slices.Contains(seen, e) {
			panic(fmt.Errorf("rally: %s is recursive without a struct in the cycle, which is not supported: wrap it in a struct", t))
		}
		seen = append(seen, e)
	}
}

func fieldByIndex(v reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		v = v.Field(i)
	}
	return v
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

type field struct {
	name      string
	goName    string
	index     []int
	typ       reflect.Type
	omitEmpty bool
	omitZero  bool
	required  bool
	nullable  bool

	rules *rules
	items *rules

	def         []byte
	description string
	example     []byte
}

var (
	fieldsCache = map[reflect.Type][]*field{}
	located     = map[reflect.Type][]reflect.StructField{}
)

func fieldsOf(root reflect.Type) []*field {
	if fs, ok := fieldsCache[root]; ok {
		return fs
	}
	var fs []*field
	var params []reflect.StructField
	paths := map[string]string{}
	var walk func(t reflect.Type, base []int, prefix string)
	walk = func(t reflect.Type, base []int, prefix string) {
		for i := range t.NumField() {
			sf := t.Field(i)
			where := t.String() + "." + sf.Name
			tag := sf.Tag.Get("json")
			name, opts, comma := strings.Cut(tag, ",")
			if sf.Anonymous && name == "" {
				checkTags(where, sf.Tag, ignoredTags)
				if sf.Type.Kind() == reflect.Pointer && sf.Type.Elem().Kind() == reflect.Struct {
					panic(fmt.Errorf("rally: embedded pointer %s in %s is not supported, embed the struct by value", sf.Type, t))
				}
				if sf.Type.Kind() == reflect.Struct {
					walk(sf.Type, append(slices.Clip(base), i), prefix+sf.Name+".")
					continue
				}
			}
			if in, _ := paramLocation(sf); in != 0 && sf.Name != "_" {
				sf.Index = append(slices.Clip(base), i)
				params = append(params, sf)
				continue
			}
			if !sf.IsExported() && sf.Name != "_" && tag != "" && tag != "-" {
				panic(fmt.Errorf("rally: %s is unexported, so its json tag has no effect: export it or remove the tag", where))
			}
			if sf.Name == "_" || tag == "-" || !sf.IsExported() {
				checkTags(where, sf.Tag, ignoredTags)
				continue
			}
			if name == "" {
				checkTags(where, sf.Tag, knownTags)
				panic(fmt.Errorf("rally: %s needs a tag that says where it goes: json:\"name\" for a JSON property; path, query, header or cookie for a parameter of a handler's input; header for a header of its output", where))
			}
			if prev, ok := paths[name]; ok {
				panic(fmt.Errorf("rally: JSON property %q is declared twice in %s (%s and %s): rename one or remove it", name, root, prev, prefix+sf.Name))
			}
			paths[name] = prefix + sf.Name
			if comma && opts == "" && name != "-" {
				panic(fmt.Errorf("rally: empty json option on %s: remove the extra comma", where))
			}
			f := newField(where, sf, name, opts)
			f.index = append(slices.Clip(base), i)
			fs = append(fs, f)
		}
	}
	walk(root, nil, "")
	fieldsCache[root], located[root] = fs, params
	return fs
}

func newField(where string, sf reflect.StructField, name, jsonOpts string) *field {
	f := &field{name: name, goName: sf.Name, typ: sf.Type}
	for opt := range strings.SplitSeq(jsonOpts, ",") {
		switch opt {
		case "":
			if jsonOpts == "" {
				continue
			}
			panic(fmt.Errorf("rally: empty json option on %s: remove the extra comma", where))
		case "omitempty":
			f.omitEmpty = true
		case "omitzero":
			f.omitZero = true
		case "string":
			panic(fmt.Errorf("rally: the json \",string\" option is not supported (%s)", where))
		default:
			panic(fmt.Errorf("rally: unknown json option %q on %s: use omitempty or omitzero", opt, where))
		}
	}
	tag := sf.Tag
	defTag, hasDefault := tag.Lookup("default")
	f.required = !f.omitEmpty && !f.omitZero && !hasDefault
	f.nullable = sf.Type.Kind() == reflect.Pointer && !f.omitEmpty && !f.omitZero
	f.rules, f.items = parseRules(where, tag, sf.Type, fieldTags)
	if hasDefault {
		f.def = parseValue(where, f, "default", defTag)
	}
	if example, ok := tag.Lookup("example"); ok {
		f.example = parseValue(where, f, "example", example)
	}
	f.description = tag.Get("description")
	return f
}

func parseValue(where string, f *field, name, raw string) []byte {
	t := deref(f.typ)
	raw = jsonValue(where, t, name, raw)
	d := &decodeState{}
	err := d.decode(compileDecoder(t, f.rules, f.items, false), []byte(raw), reflect.New(t).Elem(), name)
	if err == nil && len(d.errs) > 0 {
		err = &d.errs[0]
	}
	if err != nil {
		panic(fmt.Errorf("rally: invalid %s %s on %s: %v", name, raw, where, err))
	}
	return []byte(raw)
}

func jsonValue(where string, t reflect.Type, name, raw string) string {
	t = deref(t)
	k := kindOf(t)
	if k == kindSlice {
		if strings.HasPrefix(raw, "[") {
			panic(fmt.Errorf("rally: invalid %s %s on %s: list values are comma-separated", name, raw, where))
		}
		k = kindOf(deref(t.Elem()))
		items := splitCSV(raw)
		for _, item := range items {
			if item == "" || strings.TrimSpace(item) != item {
				panic(fmt.Errorf("rally: list item %q of the %s of %s is empty or has spaces around it: write list values as a,b,c", item, name, where))
			}
		}
		if k == kindString || k == kindText {
			for i, item := range items {
				items[i] = jsonQuote(item)
			}
		}
		raw = "[" + strings.Join(items, ",") + "]"
	} else if k == kindString || k == kindText {
		raw = jsonQuote(raw)
	}
	if k == kindSlice || k == kindMap || k == kindStruct {
		panic(fmt.Errorf("rally: %s is not supported on %s: only on strings, numbers, booleans and their slices", name, where))
	}
	return raw
}

func jsonQuote(s string) string { return string(appendString(nil, s)) }

var ruleTags = []string{
	"pattern", "enum", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	"minLength", "maxLength", "minItems", "maxItems", "uniqueItems", "minProperties", "maxProperties",
}

var (
	docTags            = []string{"description", "example"}
	fieldTags          = slices.Concat([]string{"json", "default"}, docTags, ruleTags)
	responseHeaderTags = slices.Concat([]string{"header"}, docTags)
	ignoredTags        = []string{"json"}
	knownTags          = slices.Concat([]string{"path", "query", "header", "cookie"}, fieldTags)
)

func checkTags(where string, tag reflect.StructTag, allowed []string) {
	for _, name := range tagNames(where, tag) {
		if slices.Contains(knownTags, name) {
			if !slices.Contains(allowed, name) {
				panic(fmt.Errorf("rally: the %s tag has no effect on %s", name, where))
			}
			if v := tag.Get(name); name == "uniqueItems" && v != "true" {
				panic(fmt.Errorf("rally: invalid uniqueItems tag %q on %s: expected true, or no tag", v, where))
			}
			continue
		}
		panic(fmt.Errorf("rally: the %s tag is not supported (%s)", name, where))
	}
}

func tagNames(where string, tag reflect.StructTag) []string {
	var names []string
	for {
		tag = reflect.StructTag(strings.TrimLeft(string(tag), " "))
		if tag == "" {
			return names
		}
		i := 0
		for i < len(tag) && tag[i] > ' ' && tag[i] != ':' && tag[i] != '"' && tag[i] != 0x7f {
			i++
		}
		if i == 0 || i+1 >= len(tag) || tag[i] != ':' || tag[i+1] != '"' {
			panic(fmt.Errorf("rally: malformed struct tag on %s at %s: write key:\"value\" pairs separated by spaces", where, tag))
		}
		name := string(tag[:i])
		tag = tag[i+1:]
		i = 1
		for i < len(tag) && tag[i] != '"' {
			if tag[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(tag) {
			panic(fmt.Errorf("rally: malformed struct tag on %s: the value of %s is not closed", where, name))
		}
		if slices.Contains(names, name) {
			panic(fmt.Errorf("rally: the %s tag is written twice on %s", name, where))
		}
		names = append(names, name)
		tag = tag[i+1:]
	}
}
