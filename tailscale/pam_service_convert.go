// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// pamJSONName is the camelCase JSON name of a Terraform attribute name.
func pamJSONName(name string) string {
	if n, ok := pamJSONNameOverrides[name]; ok {
		return n
	}
	var b strings.Builder
	upper := false
	for _, r := range name {
		switch {
		case r == '_':
			upper = true
		case upper:
			b.WriteRune(unicode.ToUpper(r))
			upper = false
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// pamIsRedacted reports whether v is the API's {"redacted": true} placeholder.
func pamIsRedacted(v any) bool {
	m, ok := v.(map[string]any)
	return ok && len(m) == 1 && m["redacted"] == true
}

// pamWriteOnly holds the configuration, the only source of write-only values.
type pamWriteOnly struct {
	// Config and State are the value in the configuration and in the prior
	// state of what is being converted, or nil.
	Config attr.Value
	// State is the prior state of the object. A write-only value is sent if
	// its block is not in State, its version differs from the one in State,
	// or it replaces a credential in State. Otherwise it is sent as
	// {"redacted": true}, which keeps the stored one.
	State attr.Value
}

// pamAttributes are the attributes of v, if it is a known object.
func pamAttributes(v attr.Value) (map[string]attr.Value, bool) {
	obj, ok := v.(types.Object)
	if !ok || obj.IsNull() || obj.IsUnknown() {
		return nil, false
	}
	return obj.Attributes(), true
}

// pamElements are the elements of v, if it is a known list.
func pamElements(v attr.Value) []attr.Value {
	list, ok := v.(types.List)
	if !ok || list.IsNull() || list.IsUnknown() {
		return nil
	}
	return list.Elements()
}

// pamIsKeyedSecrets reports whether b is a list of credentials by key, like
// secret_headers, which the document holds as an object.
func pamIsKeyedSecrets(b schema.ListNestedBlock) bool {
	_, ok := b.NestedObject.Attributes["value"+pamWriteOnlySuffix]
	return ok
}

// pamElementKey is the key of an element of a list of keyed secrets.
func pamElementKey(v attr.Value) string {
	attrs, _ := pamAttributes(v)
	key, _ := attrs["key"].(types.String)
	return key.ValueString()
}

var pamRedacted = map[string]any{"redacted": true}

func pamObjectToJSON(b schema.SingleNestedBlock, obj types.Object, wo pamWriteOnly) (map[string]any, error) {
	out, err := pamFieldsToJSON(b.Attributes, b.Blocks, obj, wo)
	if err != nil {
		return nil, err
	}
	// The document names the block that is set, and leaves out a marker.
	vals := obj.Attributes()
	for _, c := range pamChoices(b) {
		for _, name := range c.blocks {
			if v := vals[name]; v == nil || v.IsNull() || v.IsUnknown() {
				continue
			}
			out[c.attr] = c.value(name)
			if pamIsMarker(b.Blocks[name]) {
				delete(out, pamJSONName(name))
			}
		}
	}
	return out, nil
}

func pamFieldsToJSON(attrs map[string]schema.Attribute, blocks map[string]schema.Block, obj types.Object, wo pamWriteOnly) (map[string]any, error) {
	out := map[string]any{}
	vals := obj.Attributes()
	configVals, _ := pamAttributes(wo.Config)
	stateVals, inState := pamAttributes(wo.State)
	newBlock := !inState
	for name, a := range attrs {
		if a.IsWriteOnly() || strings.HasSuffix(name, pamVersionSuffix) {
			continue
		}
		v, ok := vals[name]
		if !ok || v.IsNull() || v.IsUnknown() {
			continue
		}
		jv, err := pamPrimitiveToJSON(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out[pamJSONName(name)] = jv
	}
	for name, a := range attrs {
		if !a.IsWriteOnly() {
			continue
		}
		v, ok := configVals[name]
		if !ok || v.IsNull() {
			continue
		}
		base := strings.TrimSuffix(name, pamWriteOnlySuffix)
		key := pamJSONName(base)
		send := newBlock || !vals[base+pamVersionSuffix].Equal(stateVals[base+pamVersionSuffix])
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("%s conflicts with %s", name, base)
		}
		if sv := stateVals[base]; !send && (sv == nil || sv.IsNull()) {
			out[key] = pamRedacted
			continue
		}
		jv, err := pamPrimitiveToJSON(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out[key] = jv
	}
	for name, b := range blocks {
		v, ok := vals[name]
		if !ok || v.IsNull() || v.IsUnknown() {
			continue
		}
		jv, err := pamBlockToJSON(b, v, pamWriteOnly{Config: configVals[name], State: stateVals[name]})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if jv != nil {
			out[pamJSONName(name)] = jv
		}
	}
	return out, nil
}

func pamBlockToJSON(b schema.Block, v attr.Value, wo pamWriteOnly) (any, error) {
	switch b := b.(type) {
	case schema.SingleNestedBlock:
		obj, ok := v.(types.Object)
		if !ok {
			return nil, fmt.Errorf("unexpected value type %T", v)
		}
		return pamObjectToJSON(b, obj, wo)
	case schema.ListNestedBlock:
		elems := pamElements(v)
		if len(elems) == 0 {
			return nil, nil
		}
		if pamIsKeyedSecrets(b) {
			return pamKeyedSecretsToJSON(b, elems, wo)
		}
		out := []any{}
		for i, e := range elems {
			obj, ok := e.(types.Object)
			if !ok {
				return nil, fmt.Errorf("unexpected value type %T", e)
			}
			m, err := pamFieldsToJSON(b.NestedObject.Attributes, b.NestedObject.Blocks, obj, pamWriteOnly{})
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out = append(out, m)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unsupported block type %T", b)
}

// pamKeyedSecretsToJSON converts the elements of a list of keyed secrets to
// the object the document holds them as. A write-only value is matched to
// its prior state by key.
func pamKeyedSecretsToJSON(b schema.ListNestedBlock, elems []attr.Value, wo pamWriteOnly) (map[string]any, error) {
	config := pamElements(wo.Config)
	state := map[string]attr.Value{}
	for _, e := range pamElements(wo.State) {
		state[pamElementKey(e)] = e
	}
	out := map[string]any{}
	for i, e := range elems {
		obj, ok := e.(types.Object)
		if !ok {
			return nil, fmt.Errorf("unexpected value type %T", e)
		}
		key := pamElementKey(e)
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("%q is set more than once", key)
		}
		sub := pamWriteOnly{State: state[key]}
		if i < len(config) {
			sub.Config = config[i]
		}
		m, err := pamFieldsToJSON(b.NestedObject.Attributes, b.NestedObject.Blocks, obj, sub)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", key, err)
		}
		out[key] = m["value"]
	}
	return out, nil
}

// pamPrimitiveToJSON converts a string, number, boolean or list of them.
func pamPrimitiveToJSON(v attr.Value) (any, error) {
	if v.IsNull() || v.IsUnknown() {
		return nil, nil
	}
	switch v := v.(type) {
	case types.String:
		return v.ValueString(), nil
	case types.Int64:
		return v.ValueInt64(), nil
	case types.Bool:
		return v.ValueBool(), nil
	case types.List:
		out := []any{}
		for i, e := range v.Elements() {
			jv, err := pamPrimitiveToJSON(e)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out = append(out, jv)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unsupported value type %T", v)
}

// pamObjectFromJSON converts m to an object of b. prior supplies the redacted
// credentials and whether an empty value the API omits is null or empty.
func pamObjectFromJSON(b schema.SingleNestedBlock, m map[string]any, prior types.Object) (types.Object, error) {
	// The block the document names is set, even if the document leaves it
	// out, as it does a marker.
	for _, c := range pamChoices(b) {
		value, _ := m[c.attr].(string)
		if name := c.block(value); name != "" && m[pamJSONName(name)] == nil {
			m = maps.Clone(m)
			m[pamJSONName(name)] = map[string]any{}
		}
	}
	return pamFieldsFromJSON(b.Attributes, b.Blocks, m, prior)
}

func pamFieldsFromJSON(attrs map[string]schema.Attribute, blocks map[string]schema.Block, m map[string]any, prior types.Object) (types.Object, error) {
	priorVals := map[string]attr.Value{}
	if !prior.IsNull() && !prior.IsUnknown() {
		priorVals = prior.Attributes()
	}
	attrTypes := map[string]attr.Type{}
	vals := map[string]attr.Value{}
	for name, a := range attrs {
		attrTypes[name] = a.GetType()
		if a.IsWriteOnly() {
			vals[name] = pamNull(a.GetType())
			continue
		}
		if strings.HasSuffix(name, pamVersionSuffix) {
			// Not part of the document.
			vals[name] = pamNull(a.GetType())
			if pv := priorVals[name]; pv != nil {
				vals[name] = pv
			}
			continue
		}
		jv, ok := m[pamJSONName(name)]
		v, err := pamValueFromJSON(a, jv, ok, priorVals[name])
		if err != nil {
			return types.Object{}, fmt.Errorf("%s: %w", name, err)
		}
		vals[name] = v
	}
	for name, b := range blocks {
		attrTypes[name] = b.Type()
		jv := m[pamJSONName(name)]
		v, err := pamBlockFromJSON(b, jv, priorVals[name])
		if err != nil {
			return types.Object{}, fmt.Errorf("%s: %w", name, err)
		}
		vals[name] = v
	}
	obj, diags := types.ObjectValue(attrTypes, vals)
	if diags.HasError() {
		return types.Object{}, fmt.Errorf("building object: %v", diags)
	}
	return obj, nil
}

func pamBlockFromJSON(b schema.Block, jv any, prior attr.Value) (attr.Value, error) {
	switch b := b.(type) {
	case schema.SingleNestedBlock:
		objType := b.Type().(types.ObjectType)
		if jv == nil {
			return types.ObjectNull(objType.AttrTypes), nil
		}
		m, ok := jv.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("want an object, got %T", jv)
		}
		priorObj, ok := prior.(types.Object)
		if !ok {
			priorObj = types.ObjectNull(objType.AttrTypes)
		}
		return pamObjectFromJSON(b, m, priorObj)

	case schema.ListNestedBlock:
		// An absent list block is an empty list, never null.
		objType := b.NestedObject.Type().(types.ObjectType)
		priorElems := pamElements(prior)
		elems := []attr.Value{}
		if jv != nil && pamIsKeyedSecrets(b) {
			m, ok := jv.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("want an object, got %T", jv)
			}
			// In the order of the prior state, then by key: the document
			// has no order.
			priorByKey := map[string]attr.Value{}
			var keys []string
			for _, e := range priorElems {
				key := pamElementKey(e)
				if _, ok := m[key]; ok && priorByKey[key] == nil {
					priorByKey[key] = e
					keys = append(keys, key)
				}
			}
			for _, key := range slices.Sorted(maps.Keys(m)) {
				if priorByKey[key] == nil {
					keys = append(keys, key)
				}
			}
			for _, key := range keys {
				priorObj, ok := priorByKey[key].(types.Object)
				if !ok {
					priorObj = types.ObjectNull(objType.AttrTypes)
				}
				obj, err := pamFieldsFromJSON(b.NestedObject.Attributes, b.NestedObject.Blocks, map[string]any{"key": key, "value": m[key]}, priorObj)
				if err != nil {
					return nil, fmt.Errorf("%q: %w", key, err)
				}
				elems = append(elems, obj)
			}
		} else if jv != nil {
			list, ok := jv.([]any)
			if !ok {
				return nil, fmt.Errorf("want a list, got %T", jv)
			}
			for i, e := range list {
				m, ok := e.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("[%d]: want an object, got %T", i, e)
				}
				priorObj := types.ObjectNull(objType.AttrTypes)
				if i < len(priorElems) {
					if po, ok := priorElems[i].(types.Object); ok {
						priorObj = po
					}
				}
				obj, err := pamFieldsFromJSON(b.NestedObject.Attributes, b.NestedObject.Blocks, m, priorObj)
				if err != nil {
					return nil, fmt.Errorf("[%d]: %w", i, err)
				}
				elems = append(elems, obj)
			}
		}
		v, diags := types.ListValue(objType, elems)
		if diags.HasError() {
			return nil, fmt.Errorf("building list: %v", diags)
		}
		return v, nil
	}
	return nil, fmt.Errorf("unsupported block type %T", b)
}

func pamValueFromJSON(a schema.Attribute, jv any, present bool, prior attr.Value) (attr.Value, error) {
	t := a.GetType()
	priorKnown := prior != nil && !prior.IsNull() && !prior.IsUnknown()

	if !present || jv == nil {
		if _, ok := a.(schema.BoolAttribute); ok {
			return types.BoolValue(false), nil
		}
		if priorKnown && pamIsEmpty(prior) {
			return prior, nil
		}
		return pamNull(t), nil
	}

	if _, ok := a.(schema.StringAttribute); ok && pamIsRedacted(jv) {
		// Keep the state's value of a redacted credential.
		if priorKnown {
			return prior, nil
		}
		return types.StringNull(), nil
	}

	v, err := pamPrimitiveFromJSON(t, jv)
	if err != nil {
		return nil, err
	}
	if !priorKnown && pamIsEmpty(v) {
		return pamNull(t), nil
	}
	return v, nil
}

func pamPrimitiveFromJSON(t attr.Type, jv any) (attr.Value, error) {
	if jv == nil {
		return pamNull(t), nil
	}
	switch t := t.(type) {
	case basetypes.StringType:
		s, ok := jv.(string)
		if !ok {
			return nil, fmt.Errorf("want a string, got %T", jv)
		}
		return types.StringValue(s), nil
	case basetypes.Int64Type:
		f, ok := jv.(float64)
		if !ok {
			return nil, fmt.Errorf("want a number, got %T", jv)
		}
		return types.Int64Value(int64(f)), nil
	case basetypes.BoolType:
		b, ok := jv.(bool)
		if !ok {
			return nil, fmt.Errorf("want a boolean, got %T", jv)
		}
		return types.BoolValue(b), nil
	case basetypes.ListType:
		list, ok := jv.([]any)
		if !ok {
			return nil, fmt.Errorf("want a list, got %T", jv)
		}
		elems := []attr.Value{}
		for i, e := range list {
			v, err := pamPrimitiveFromJSON(t.ElemType, e)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			elems = append(elems, v)
		}
		v, diags := types.ListValue(t.ElemType, elems)
		if diags.HasError() {
			return nil, fmt.Errorf("building list: %v", diags)
		}
		return v, nil
	}
	return nil, fmt.Errorf("unsupported type %T", t)
}

func pamNull(t attr.Type) attr.Value {
	switch t := t.(type) {
	case basetypes.StringType:
		return types.StringNull()
	case basetypes.Int64Type:
		return types.Int64Null()
	case basetypes.BoolType:
		return types.BoolNull()
	case basetypes.ListType:
		return types.ListNull(t.ElemType)
	case basetypes.ObjectType:
		return types.ObjectNull(t.AttrTypes)
	}
	panic(fmt.Sprintf("pamNull: unsupported type %T", t))
}

// pamIsEmpty reports whether v is a value the API omits: "", 0 or empty.
func pamIsEmpty(v attr.Value) bool {
	switch v := v.(type) {
	case types.String:
		return v.ValueString() == ""
	case types.Int64:
		return v.ValueInt64() == 0
	case types.List:
		return len(v.Elements()) == 0
	}
	return false
}
