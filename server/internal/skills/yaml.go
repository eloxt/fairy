package skills

import (
	"errors"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// yamlMaxWork bounds total node/alias expansion work to prevent billion-laughs YAML alias bombs.
const (
	yamlMaxWork  = 100000
	yamlMaxDepth = 1000
)

var (
	reYAMLNull  = regexp.MustCompile(`^(?:~|[Nn]ull|NULL)?$`)
	reYAMLBool  = regexp.MustCompile(`^(?:[Tt]rue|TRUE|[Ff]alse|FALSE)$`)
	reYAMLOct   = regexp.MustCompile(`^0o[0-7]+$`)
	reYAMLInt   = regexp.MustCompile(`^[-+]?[0-9]+$`)
	reYAMLHex   = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	reYAMLNaN   = regexp.MustCompile(`^(?:[-+]?\.(?:inf|Inf|INF)|\.nan|\.NaN|\.NAN)$`)
	reYAMLExp   = regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)[eE][-+]?[0-9]+$`)
	reYAMLFloat = regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9]+\.[0-9]*)$`)
)

const yamlNotPlainStyle = yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle

// parseYAML decodes a single YAML 1.2 document into Go primitives (map[string]any, []any, string,
// bool, float64, nil) while enforcing yamlMaxWork and yamlMaxDepth against alias bombs and rejecting
// duplicate mapping keys or multi-document streams.
func parseYAML(src string) (any, error) {
	dec := yaml.NewDecoder(strings.NewReader(src))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, errors.New("yaml: source contains multiple documents")
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	c := &yamlConv{}
	return c.value(doc.Content[0], 0)
}

type yamlConv struct {
	work int
}

func (c *yamlConv) value(n *yaml.Node, depth int) (any, error) {
	c.work++
	if c.work > yamlMaxWork || depth > yamlMaxDepth {
		return nil, errors.New("yaml: document exceeds safe expansion limit")
	}
	switch n.Kind {
	case yaml.AliasNode:
		if n.Alias == nil {
			return nil, errors.New("yaml: unresolved alias")
		}
		return c.value(n.Alias, depth+1)
	case yaml.ScalarNode:
		return resolveYAMLScalar(n), nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, elem := range n.Content {
			v, err := c.value(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		var seen []any
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn := n.Content[i]
			aliasSteps := 0
			for kn.Kind == yaml.AliasNode && kn.Alias != nil {
				aliasSteps++
				c.work++
				if c.work > yamlMaxWork || aliasSteps > yamlMaxDepth {
					return nil, errors.New("yaml: alias cycle or expansion limit exceeded")
				}
				kn = kn.Alias
			}
			if kn.Kind != yaml.ScalarNode {
				return nil, errors.New("yaml: collection keys are not supported")
			}
			k := resolveYAMLScalar(kn)
			for _, prev := range seen {
				if yamlSameKey(prev, k) {
					return nil, errors.New("yaml: duplicate mapping key")
				}
			}
			seen = append(seen, k)
			v, err := c.value(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			out[yamlKeyString(k)] = v
		}
		return out, nil
	default:
		return nil, errors.New("yaml: unexpected node kind")
	}
}

func yamlSameKey(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	default:
		return false
	}
}

func yamlKeyString(k any) string {
	switch x := k.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		switch {
		case math.IsNaN(x):
			return "NaN"
		case math.IsInf(x, 1):
			return "Infinity"
		case math.IsInf(x, -1):
			return "-Infinity"
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return ""
	}
}

func resolveYAMLScalar(n *yaml.Node) any {
	if n.Style&yaml.TaggedStyle != 0 {
		switch n.ShortTag() {
		case "!!null", "!!bool", "!!int", "!!float":
			if v, ok := resolveYAMLPlain(n.Value); ok {
				return v
			}
		}
		return n.Value
	}
	if n.Style&yamlNotPlainStyle != 0 {
		return n.Value
	}
	v, _ := resolveYAMLPlain(n.Value)
	return v
}

func resolveYAMLPlain(s string) (any, bool) {
	switch {
	case reYAMLNull.MatchString(s):
		return nil, true
	case reYAMLBool.MatchString(s):
		return s[0] == 't' || s[0] == 'T', true
	case reYAMLOct.MatchString(s):
		return yamlBigFloat(s[2:], 8), true
	case reYAMLInt.MatchString(s):
		f, _ := strconv.ParseFloat(s, 64)
		return f, true
	case reYAMLHex.MatchString(s):
		return yamlBigFloat(s[2:], 16), true
	case reYAMLNaN.MatchString(s):
		if strings.HasSuffix(s, "nan") || strings.HasSuffix(s, "NaN") || strings.HasSuffix(s, "NAN") {
			return math.NaN(), true
		}
		if s[0] == '-' {
			return math.Inf(-1), true
		}
		return math.Inf(1), true
	case reYAMLExp.MatchString(s), reYAMLFloat.MatchString(s):
		f, _ := strconv.ParseFloat(s, 64)
		return f, true
	}
	return s, false
}

func yamlBigFloat(digits string, base int) float64 {
	i, ok := new(big.Int).SetString(digits, base)
	if !ok {
		return math.NaN()
	}
	f, _ := new(big.Float).SetInt(i).Float64()
	return f
}
