package admission

import (
	"errors"
	"math"
)

var ErrInvalidJSON = errors.New("invalid JSON")

type Kind uint8

const (
	Chat Kind = iota
	Native
	Decisions
	Images
	AudioJSON
)

type Estimate struct {
	Decode  Plan
	Execute Plan
}

func times(n, b int64) int64 {
	if n < 0 || b < 0 || n > 0 && b > math.MaxInt64/n {
		return math.MaxInt64
	}
	return n * b
}

func (s shape) materialized() int64 {
	// Allocation envelopes for object tables, member slots, slice growth
	// and boxed values. Includes duplicate keys even if the decoder folds them.
	var graph int64
	for _, x := range [][2]int64{{s.Objects, 512}, {s.Members, 96}, {s.Arrays, 48}, {s.Elements, 32}, {s.Strings, 24}, {s.Scalars, 24}} {
		graph = plus(graph, times(x[0], x[1]))
	}
	return graph
}

// EstimateJSON scans without allocating a graph. Upload buffers use actual
// capacity. Decode accounts for simultaneous typed and opaque views, then
// execution replaces the transient parse space with retained history plus
// serialization and response headroom. Extra covers the outer admin envelope.
func EstimateJSON(raw []byte, kind Kind, extra int64) (Estimate, error) {
	s, err := scanJSON(raw)
	if err != nil {
		return Estimate{}, err
	}
	if extra < 0 {
		return Estimate{}, ErrTooLarge
	}
	graph := s.materialized()
	wire := plus(s.Bytes, s.ExpansionBytes)
	e := Estimate{Decode: Plan{Held: plus(int64(cap(raw)), extra)}, Execute: Plan{Held: extra}}
	switch kind {
	case Chat, Images:
		e.Decode.Growth = plus(graph, times(s.Bytes, 3))
		if s.Media {
			// Normalization temporarily needs encoded blocks and decoded media.
			e.Decode.Growth = plus(e.Decode.Growth, times(s.Bytes, 3))
		}
		e.Execute.Held = plus(extra, plus(s.Bytes, graph/3*2))
		e.Execute.build = plus(times(wire, 3), graph/2)
		e.Execute.Growth = e.Execute.build
		if kind == Images {
			e.Execute.Growth = plus(e.Execute.Growth, ImageWorkspace)
		}
	case Native, Decisions:
		// These paths preserve opaque input. Array items and references may
		// also be decoded to enforce ownership and extract request fields.
		e.Decode.Growth = plus(graph, times(s.Bytes, 2))
		e.Execute.Held = plus(extra, plus(s.Bytes, graph/3))
		e.Execute.build = times(wire, 2)
		e.Execute.Growth = plus(e.Execute.build, ResponsePlan().Growth)
	case AudioJSON:
		// Keep the original JSON, strict file decoder and decoded base64.
		// Multipart and its replay are separately bounded by the adapters.
		e.Decode.Growth = plus(graph, times(s.Bytes, 5))
		e.Execute.Held = plus(extra, plus(s.Bytes, s.Bytes/4*3))
		e.Execute.Growth = plus(times(s.Bytes, 2), 2*MiB)
	default:
		return Estimate{}, ErrTooLarge
	}
	// Make sure known serialization peaks can fit before materialization.
	// This includes HTML escaping even for extension fields.
	e.Decode.Growth = max(e.Decode.Growth, plus(e.Execute.Held, e.Execute.Growth)-e.Decode.Held)
	return e, nil
}

// After validation, a plain text message owns a typed slot, strings and
// a writable empty extension map, without the decoded object table. Its
// minimum 832-byte structural estimate included ~554 retained bytes. Return
// only 256 of those (measured table saving ~330 B); keep the text, escaping,
// encode scratch, optional fields and the full pre-decode peak unchanged.
func (p Plan) CompactText(messages int) Plan {
	if messages > 0 {
		saving := times(int64(messages), 256)
		if saving <= p.Held {
			p.Held -= saving
		}
	}
	return p
}

// Cap decoded output and re-encoding headroom independently of the size of
// the input prompt. A small request can produce a large embedded image.
const ImageWorkspace int64 = 48 * MiB

func ResponsePlan() Plan { return Plan{Growth: MiB} }

// A public multipart request keeps the upload through the last attempt.
// Budget space for metadata, a model/boundary rewrite and a response.
func Multipart(raw []byte) Estimate {
	n := int64(len(raw))
	held := int64(cap(raw))
	return Estimate{
		Decode:  Plan{Held: held, Growth: plus(2*MiB, times(n, 2))},
		Execute: Plan{Held: held, Growth: plus(n, 2*MiB), build: plus(n, MiB)},
	}
}
