package rally

import (
	"cmp"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/r-witz/rally/internal/pattern"
)

type bound struct {
	text string
	dec  decimal
	f    float64
	f32  float64
}

type rules struct {
	minimum, maximum                   *bound
	exclusiveMinimum, exclusiveMaximum *bound
	multipleOf                         *bound

	minLength, maxLength *int
	pattern              string
	compiled             *pattern.Pattern

	enum enumRule

	minItems, maxItems           *int
	unique                       func(v reflect.Value) bool
	minProperties, maxProperties *int

	expMinLength, expMaxLength, expPattern, expMinItems, expMaxItems rawJSON
	expMinProperties, expMaxProperties                               rawJSON
}

type enumRule struct {
	values []any
	strs   []string
	nums   []bound
	exp    rawJSON
}

func stringRules(r *rules) *rules {
	if r != nil && (r.minLength != nil || r.maxLength != nil || r.compiled != nil || r.enum.strs != nil) {
		return r
	}
	return nil
}

func numberRules(r *rules) *rules {
	if r != nil && (r.minimum != nil || r.maximum != nil || r.exclusiveMinimum != nil || r.exclusiveMaximum != nil || r.multipleOf != nil || r.enum.nums != nil) {
		return r
	}
	return nil
}

func sizeBounded(r *rules) bool { return r != nil && (r.maxItems != nil || r.maxProperties != nil) }

func newBound(s string) (bound, bool) {
	d, ok := parseDecimal(s)
	if !ok {
		return bound{}, false
	}
	f, _ := strconv.ParseFloat(s, 64)
	f32, _ := strconv.ParseFloat(s, 32)
	return bound{text: s, dec: d, f: f, f32: f32}, true
}

func parseRules(where string, tag reflect.StructTag, t reflect.Type, allowed []string) (value, items *rules) {
	checkTags(where, tag, allowed)
	base := deref(t)
	isSlice := kindOf(base) == kindSlice
	isMap := kindOf(base) == kindMap
	scalar := base
	if isSlice {
		scalar = deref(base.Elem())
	}
	k := kindOf(scalar)
	isNum := k == kindInt || k == kindUint || k == kindFloat
	isStr := k == kindString || k == kindText && scalar != timeType && scalar != uuidType

	bad := func(name string) {
		panic(fmt.Errorf("rally: tag %s is not valid on %s of type %s", name, where, t))
	}
	numberTag := func(name string) *bound {
		v, ok := tag.Lookup(name)
		if !ok {
			return nil
		}
		if !isNum {
			bad(name)
		}
		b, ok := newBound(v)
		if !ok {
			panic(fmt.Errorf("rally: invalid %s tag %q on %s: expected a JSON number", name, v, where))
		}
		return &b
	}
	intTag := func(name string, valid bool) *int {
		v, ok := tag.Lookup(name)
		if !ok {
			return nil
		}
		if !valid {
			bad(name)
		}
		d, ok := parseDecimal(v)
		mag, fits, frac := d.magnitude()
		if !ok || d.neg || frac || !fits || mag > math.MaxInt32 {
			panic(fmt.Errorf("rally: invalid %s tag %q on %s: expected a non-negative integer", name, v, where))
		}
		n := int(mag)
		return &n
	}

	s := &rules{}
	s.minimum = numberTag("minimum")
	s.maximum = numberTag("maximum")
	s.exclusiveMinimum = numberTag("exclusiveMinimum")
	s.exclusiveMaximum = numberTag("exclusiveMaximum")
	if s.multipleOf = numberTag("multipleOf"); s.multipleOf != nil && s.multipleOf.dec.sign() <= 0 {
		panic(fmt.Errorf("rally: invalid multipleOf tag %q on %s: expected a number greater than 0", s.multipleOf.text, where))
	}
	s.minLength = intTag("minLength", isStr)
	if k == kindText && s.minLength != nil && *s.minLength == 0 {
		panic(fmt.Errorf("rally: minLength 0 has no effect on %s: an empty %s is always rejected", where, scalar))
	}
	s.maxLength = intTag("maxLength", isStr)
	if p, ok := tag.Lookup("pattern"); ok {
		if !isStr {
			bad("pattern")
		}
		compiled, err := pattern.Compile(p)
		if err != nil {
			panic(fmt.Errorf("rally: invalid pattern %q on %s: %v", p, where, err))
		}
		s.pattern, s.compiled = p, compiled
		s.expPattern = rawJSON(appendString(nil, p))
	}
	if e, ok := tag.Lookup("enum"); ok {
		for v := range strings.SplitSeq(e, ",") {
			if v == "" || strings.TrimSpace(v) != v {
				panic(fmt.Errorf("rally: enum value %q of %s is empty or has spaces around it: write enum values as a,b,c", v, where))
			}
			switch {
			case isStr:
				if slices.Contains(s.enum.strs, v) {
					panic(fmt.Errorf("rally: enum value %q of %s is listed twice", v, where))
				}
				s.enum.strs = append(s.enum.strs, v)
				s.enum.values = append(s.enum.values, v)
			case isNum:
				b, ok := newBound(v)
				if !ok {
					panic(fmt.Errorf("rally: invalid enum value %q on %s: expected a JSON number", v, where))
				}
				if slices.ContainsFunc(s.enum.nums, func(n bound) bool { return n.dec.cmp(b.dec) == 0 }) {
					panic(fmt.Errorf("rally: enum value %s of %s is listed twice", v, where))
				}
				s.enum.nums = append(s.enum.nums, b)
				s.enum.values = append(s.enum.values, json.Number(v))
			default:
				bad("enum")
			}
		}
	}

	a := &rules{}
	a.minItems = intTag("minItems", isSlice)
	a.maxItems = intTag("maxItems", isSlice)
	a.minProperties = intTag("minProperties", isMap)
	a.maxProperties = intTag("maxProperties", isMap)
	if tag.Get("uniqueItems") == "true" {
		if !isSlice || base.Elem() != scalar {
			bad("uniqueItems")
		}
		if a.unique = uniqueChecker(scalar); a.unique == nil {
			panic(fmt.Errorf("rally: uniqueItems is only supported on slices of strings, numbers and booleans (%s)", where))
		}
	}

	s.precompute()
	a.precompute()
	checkSatisfiable(where, scalar, s, a)
	if isSlice {
		return a.orNil(), s.orNil()
	}
	if isMap {
		return a.orNil(), nil
	}
	return s.orNil(), nil
}

func typeRange(t reflect.Type) (lo, hi decimal) {
	if k := kindOf(t); k == kindInt || k == kindUint {
		lo, hi := intBounds(t)
		return decimalOf(lo), decimalOf(hi)
	}
	m := math.MaxFloat64
	if t.Bits() == 32 {
		m = math.MaxFloat32
	}
	return decimalOf(strconv.FormatFloat(-m, 'g', -1, 64)), decimalOf(strconv.FormatFloat(m, 'g', -1, 64))
}

func intBounds(t reflect.Type) (lo, hi string) {
	if kindOf(t) == kindUint {
		return "0", strconv.FormatUint(1<<(t.Bits()-1)<<1-1, 10)
	}
	return strconv.FormatInt(-1<<(t.Bits()-1), 10), strconv.FormatInt(1<<(t.Bits()-1)-1, 10)
}

func checkSatisfiable(where string, scalar reflect.Type, s, a *rules) {
	k := kindOf(scalar)
	fail := func() {
		panic(fmt.Errorf("rally: the rules of %s contradict each other or its type: no value can pass them", where))
	}
	if s.minLength != nil && s.maxLength != nil && *s.minLength > *s.maxLength ||
		a.minItems != nil && a.maxItems != nil && *a.minItems > *a.maxItems ||
		a.minProperties != nil && a.maxProperties != nil && *a.minProperties > *a.maxProperties {
		fail()
	}
	isNum := k == kindInt || k == kindUint || k == kindFloat
	var tlo, thi decimal
	if isNum {
		tlo, thi = typeRange(scalar)
		lo, hi := tlo, thi
		if s.minimum != nil && s.minimum.dec.cmp(lo) > 0 {
			lo = s.minimum.dec
		}
		if s.maximum != nil && s.maximum.dec.cmp(hi) < 0 {
			hi = s.maximum.dec
		}
		loOpen, hiOpen := false, false
		if b := s.exclusiveMinimum; b != nil && b.dec.cmp(lo) >= 0 {
			lo, loOpen = b.dec, true
		}
		if b := s.exclusiveMaximum; b != nil && b.dec.cmp(hi) <= 0 {
			hi, hiOpen = b.dec, true
		}
		if c := lo.cmp(hi); c > 0 || c == 0 && (loOpen || hiOpen) {
			fail()
		}
		for _, b := range []*bound{s.exclusiveMinimum, s.exclusiveMaximum} {
			if b == nil || k != kindFloat {
				continue
			}
			stored, _ := strconv.ParseFloat(b.text, scalar.Bits())
			if short := strconv.FormatFloat(stored, 'g', -1, scalar.Bits()); decimalOf(short).cmp(b.dec) != 0 {
				panic(fmt.Errorf("rally: the exclusive bound %s of %s is not a value its type can hold (%s): write it that way", b.text, where, short))
			}
		}
		if k == kindInt && newIntSetter[int64](scalar, s).empty || k == kindUint && newIntSetter[uint64](scalar, s).empty {
			fail()
		}
		if top, _, _ := thi.magnitude(); k != kindFloat && s.multipleOf != nil && (s.multipleOf.dec.integerStep() == 0 || s.multipleOf.dec.integerStep() > top) {
			panic(fmt.Errorf("rally: the multipleOf tag %s of %s leaves only 0 in its type", s.multipleOf.text, where))
		}
	}
	for _, e := range s.enum.nums {
		d := &decodeState{}
		s.checkFloat(d, e.f, e.f, 64, []byte(e.text))
		if len(d.errs) > 0 || e.dec.cmp(tlo) < 0 || e.dec.cmp(thi) > 0 || k != kindFloat && !e.dec.integral() {
			panic(fmt.Errorf("rally: the enum value %s of %s does not pass its other rules or its type", e.text, where))
		}
		if k == kindFloat {
			stored, _ := strconv.ParseFloat(e.text, scalar.Bits())
			if short := strconv.FormatFloat(stored, 'g', -1, scalar.Bits()); decimalOf(short).cmp(e.dec) != 0 {
				panic(fmt.Errorf("rally: the enum value %s of %s is not how its type writes it (%s): write it that way", e.text, where, short))
			}
		}
	}
	others := &rules{minLength: s.minLength, maxLength: s.maxLength, compiled: s.compiled}
	d := &decodeState{}
	for _, v := range s.enum.strs {
		others.checkString(d, v)
		if k == kindText && readsText(scalar) {
			pv := reflect.New(scalar)
			newTextSetter(scalar, nil).set(d, []byte(v), pv.Elem())
			if m, ok := pv.Interface().(encoding.TextMarshaler); ok && len(d.errs) == 0 {
				if out, err := m.MarshalText(); err == nil && string(out) != v {
					panic(fmt.Errorf("rally: the enum value %q of %s is not how its type writes it (%q): write it that way", v, where, out))
				}
			}
		}
		if len(d.errs) > 0 {
			panic(fmt.Errorf("rally: the enum value %v of %s does not pass its other rules or its type: %s", v, where, d.errs[0].Code))
		}
	}
}

func enumOnly(r *rules) *rules {
	if r == nil || r.enum.values == nil {
		return nil
	}
	return &rules{enum: r.enum}
}

func withoutEnum(r *rules) *rules {
	if r == nil {
		return nil
	}
	c := *r
	c.enum = enumRule{}
	return c.orNil()
}

func (r *rules) orNil() *rules {
	if reflect.ValueOf(*r).IsZero() {
		return nil
	}
	return r
}

func (r *rules) precompute() {
	n := func(v *int) rawJSON {
		if v == nil {
			return ""
		}
		return rawJSON(strconv.Itoa(*v))
	}
	r.expMinProperties, r.expMaxProperties = n(r.minProperties), n(r.maxProperties)
	r.expMinLength, r.expMaxLength = n(r.minLength), n(r.maxLength)
	r.expMinItems, r.expMaxItems = n(r.minItems), n(r.maxItems)
	if len(r.enum.values) > 0 {
		e := []byte{'['}
		for i, v := range r.enum.values {
			if i > 0 {
				e = append(e, ',')
			}
			if s, ok := v.(string); ok {
				e = appendString(e, s)
			} else {
				e = append(e, v.(json.Number)...)
			}
		}
		r.enum.exp = rawJSON(append(e, ']'))
	}
}

func setString(d *decodeState, s string, v reflect.Value, r *rules) {
	v.SetString(s)
	if r != nil {
		r.checkString(d, s)
	}
}

func integerValue(num []byte, isInt bool) (mag uint64, neg, integral, fits bool) {
	if isInt {
		neg = num[0] == '-'
		digits := num
		if neg {
			digits = num[1:]
		}
		if len(digits) < 20 {
			for _, c := range digits {
				mag = mag*10 + uint64(c-'0')
			}
			return mag, neg, true, true
		}
		mag, err := strconv.ParseUint(string(digits), 10, 64)
		return mag, neg, true, err == nil
	}
	d := decimalOf(string(num))
	if !d.integral() {
		return 0, d.neg, false, true
	}
	mag, fits, _ = d.magnitude()
	return mag, d.neg, true, fits
}

type intSetter[T int64 | uint64] struct {
	signed             bool
	negLimit, posLimit uint64
	expMin, expMax     rawJSON
	lo, hi, exLo, exHi T
	expLo, expHi       rawJSON
	expExLo, expExHi   rawJSON
	empty              bool
	step               uint64
	hasStep            bool
	expStep            rawJSON
	enum               []T
	expEnum            rawJSON
}

func newIntSetter[T int64 | uint64](t reflect.Type, r *rules) *intSetter[T] {
	tlo, thi := typeRange(t)
	s := &intSetter[T]{signed: tlo.neg, lo: intOf[T](tlo), hi: intOf[T](thi)}
	s.exLo, s.exHi = s.lo, s.hi
	s.negLimit, s.posLimit = -uint64(s.lo), uint64(s.hi)
	expMin, expMax := intBounds(t)
	s.expMin, s.expMax = rawJSON(expMin), rawJSON(expMax)
	if r == nil {
		return s
	}
	bound := func(b *bound, atLeast, strict bool) T {
		n, ok := intAtMost[T](b.dec, strict, tlo, thi)
		if atLeast {
			n, ok = intAtLeast[T](b.dec, strict, tlo, thi)
		}
		s.empty = s.empty || !ok
		return n
	}
	if r.minimum != nil {
		s.lo, s.expLo = bound(r.minimum, true, false), rawJSON(r.minimum.text)
		if r.minimum.dec.cmp(tlo) > 0 {
			s.expMin = s.expLo
		}
	}
	if r.maximum != nil {
		s.hi, s.expHi = bound(r.maximum, false, false), rawJSON(r.maximum.text)
		if r.maximum.dec.cmp(thi) < 0 {
			s.expMax = s.expHi
		}
	}
	if r.exclusiveMinimum != nil {
		s.exLo, s.expExLo = bound(r.exclusiveMinimum, true, true), rawJSON(r.exclusiveMinimum.text)
	}
	if r.exclusiveMaximum != nil {
		s.exHi, s.expExHi = bound(r.exclusiveMaximum, false, true), rawJSON(r.exclusiveMaximum.text)
	}
	s.empty = s.empty || max(s.lo, s.exLo) > min(s.hi, s.exHi)
	for _, e := range r.enum.nums {
		s.enum = append(s.enum, intOf[T](e.dec))
	}
	s.expEnum = r.enum.exp
	if r.multipleOf != nil {
		s.step = r.multipleOf.dec.integerStep()
		s.hasStep, s.expStep = true, rawJSON(r.multipleOf.text)
	}
	return s
}

func (s *intSetter[T]) set(d *decodeState, num []byte, isInt bool, v reflect.Value) {
	mag, neg, integral, fits := integerValue(num, isInt)
	switch {
	case !integral:
		d.addErr("type", `"integer"`)
		return
	case neg && (!fits || mag > s.negLimit):
		d.addErr("minimum", s.expMin)
		return
	case !neg && (!fits || mag > s.posLimit):
		d.addErr("maximum", s.expMax)
		return
	}
	n := T(mag)
	if neg {
		n = -n
	}
	if s.signed {
		v.SetInt(int64(n))
	} else {
		v.SetUint(uint64(n))
	}
	if n < s.lo {
		d.addErr("minimum", s.expLo)
	}
	if n > s.hi {
		d.addErr("maximum", s.expHi)
	}
	if n < s.exLo {
		d.addErr("exclusiveMinimum", s.expExLo)
	}
	if n > s.exHi {
		d.addErr("exclusiveMaximum", s.expExHi)
	}
	if s.hasStep && mag%s.step != 0 {
		d.addErr("multipleOf", s.expStep)
	}
	if s.enum != nil && !slices.Contains(s.enum, n) {
		d.addErr("enum", s.expEnum)
	}
}

type floatSetter struct {
	bits  int
	exp   rawJSON
	rules *rules
}

func newFloatSetter(t reflect.Type, r *rules) *floatSetter {
	s := &floatSetter{bits: t.Bits(), exp: `"double"`, rules: numberRules(r)}
	if s.bits == 32 {
		s.exp = `"float"`
	}
	return s
}

func (s *floatSetter) set(d *decodeState, num []byte, v reflect.Value) bool {
	stored, err := strconv.ParseFloat(string(num), s.bits)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return false
	}
	if err != nil || stored == 0 && decimalOf(string(num)).sign() != 0 {
		d.addErr("format", s.exp)
		return true
	}
	v.SetFloat(stored)
	if s.rules != nil {
		f := stored
		if s.bits == 32 {
			f, _ = strconv.ParseFloat(string(num), 64)
		}
		s.rules.checkFloat(d, f, stored, s.bits, num)
	}
	return true
}

func (r *rules) checkFloat(d *decodeState, f, stored float64, bits int, num []byte) {
	compare := func(b bound) int {
		if f != b.f {
			return cmp.Compare(f, b.f)
		}
		return decimalOf(string(num)).cmp(b.dec)
	}
	exclusive := func(b bound) int {
		if bits == 32 && stored == b.f32 || bits == 64 && stored == b.f {
			return 0
		}
		return compare(b)
	}
	if r.minimum != nil && compare(*r.minimum) < 0 {
		d.addErr("minimum", rawJSON(r.minimum.text))
	}
	if r.maximum != nil && compare(*r.maximum) > 0 {
		d.addErr("maximum", rawJSON(r.maximum.text))
	}
	if r.exclusiveMinimum != nil && exclusive(*r.exclusiveMinimum) <= 0 {
		d.addErr("exclusiveMinimum", rawJSON(r.exclusiveMinimum.text))
	}
	if r.exclusiveMaximum != nil && exclusive(*r.exclusiveMaximum) >= 0 {
		d.addErr("exclusiveMaximum", rawJSON(r.exclusiveMaximum.text))
	}
	if r.multipleOf != nil && !multipleOf(decimalOf(string(num)), r.multipleOf.dec) {
		d.addErr("multipleOf", rawJSON(r.multipleOf.text))
	}
	if r.enum.nums != nil && !slices.ContainsFunc(r.enum.nums, func(e bound) bool { return compare(e) == 0 }) {
		d.addErr("enum", r.enum.exp)
	}
}

func setTime(d *decodeState, raw []byte, v reflect.Value) {
	t, _ := reflect.TypeAssert[*time.Time](v.Addr())
	if !parseRFC3339(t, raw) {
		d.addErr("format", expRFC3339)
	}
}

type textSetter struct {
	exp   rawJSON
	uuid  bool
	rules *rules
}

func newTextSetter(t reflect.Type, r *rules) *textSetter {
	s := &textSetter{rules: stringRules(r)}
	if t == uuidType {
		s.exp, s.uuid = `"uuid"`, true
	}
	return s
}

func (s *textSetter) set(d *decodeState, raw []byte, v reflect.Value) {
	if len(raw) == 0 && !s.uuid {
		d.addErr("minLength", "1")
		return
	}
	if s.rules != nil {
		s.rules.checkString(d, string(raw))
	}
	if s.uuid && !uuidShape(raw) || v.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText(raw) != nil {
		d.addErr("format", s.exp)
	}
}

func uuidShape(b []byte) bool {
	return len(b) == 36 && b[8] == '-' && b[13] == '-' && b[18] == '-' && b[23] == '-'
}

func (r *rules) checkString(d *decodeState, s string) {
	tooLong := false
	if r.minLength != nil || r.maxLength != nil {
		n := len(s)
		if r.maxLength != nil && n > *r.maxLength || r.minLength != nil && n < utf8.UTFMax**r.minLength {
			n = utf8.RuneCountInString(s)
		}
		if r.minLength != nil && n < *r.minLength {
			d.addErr("minLength", r.expMinLength)
		}
		if r.maxLength != nil && n > *r.maxLength {
			d.addErr("maxLength", r.expMaxLength)
			tooLong = true
		}
	}
	if !tooLong && r.compiled != nil && !r.compiled.Match(s) {
		d.addErr("pattern", r.expPattern)
	}
	if r.enum.strs != nil && !slices.Contains(r.enum.strs, s) {
		d.addErr("enum", r.enum.exp)
	}
}

func (r *rules) checkMap(d *decodeState, n int) {
	if r.minProperties != nil && n < *r.minProperties {
		d.addErr("minProperties", r.expMinProperties)
	}
}

func (r *rules) checkArray(d *decodeState, v reflect.Value, itemsValid bool) {
	n := v.Len()
	if r.minItems != nil && n < *r.minItems {
		d.addErr("minItems", r.expMinItems)
	}
	if itemsValid && r.unique != nil && !r.unique(v) {
		d.addErr("uniqueItems", "")
	}
}

func uniqueChecker(elem reflect.Type) func(v reflect.Value) bool {
	switch k := elem.Kind(); {
	case k == reflect.String:
		return uniqueBy(reflect.Value.String)
	case k == reflect.Bool:
		return uniqueBy(reflect.Value.Bool)
	case k >= reflect.Int && k <= reflect.Int64:
		return uniqueBy(reflect.Value.Int)
	case k >= reflect.Uint && k <= reflect.Uint64:
		return uniqueBy(reflect.Value.Uint)
	case k == reflect.Float32 || k == reflect.Float64:
		return uniqueBy(reflect.Value.Float)
	}
	return nil
}

func uniqueBy[T comparable](get func(reflect.Value) T) func(v reflect.Value) bool {
	return func(v reflect.Value) bool {
		n := v.Len()
		var buf [16]T
		if n <= len(buf) {
			for i := range n {
				buf[i] = get(v.Index(i))
				if slices.Contains(buf[:i], buf[i]) {
					return false
				}
			}
			return true
		}
		seen := make(map[T]struct{}, n)
		for i := range n {
			x := get(v.Index(i))
			if _, ok := seen[x]; ok {
				return false
			}
			seen[x] = struct{}{}
		}
		return true
	}
}
