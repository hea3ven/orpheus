package agent

import (
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// Only the timing subset of agy's CortexStepMetadata. In particular we don't
// need step_payload, command arguments, output, or model usage from SQLite.
type antigravityMetadata struct {
	created, started, completed time.Time
	tool                        string
	transitions                 []antigravityTransition
}

type antigravityTransition struct {
	status uint64
	at     time.Time
}

func (m *antigravityMetadata) decode(data antigravityProto) bool {
	for len(data) > 0 {
		field, b, _ := data.next()
		switch field {
		case 0:
			return false
		case 1, 32, 8: // created_at, started_at, completed_at
			target := &m.created
			switch field {
			case 32:
				target = &m.started
			case 8:
				target = &m.completed
			}
			if !target.IsZero() {
				return false
			}
			*target = b.timestamp()
			if target.IsZero() {
				return false
			}
		case 4: // tool_call.name
			for len(b) > 0 {
				n, v, _ := b.next()
				if n == 0 {
					return false
				}
				if n == 2 {
					m.tool = string(v)
				}
			}
		case 26: // internal_metadata
			if !m.decodeHistory(b) {
				return false
			}
		}
	}
	return !m.created.IsZero()
}

func (m *antigravityMetadata) decodeHistory(p antigravityProto) bool {
	for len(p) > 0 {
		n, b, _ := p.next()
		switch n {
		case 0:
			return false
		case 1:
			change := b.transition()
			if change.status == 0 || change.at.IsZero() {
				return false
			}
			if i := len(m.transitions); i > 0 && change.at.Before(m.transitions[i-1].at) {
				return false
			}
			m.transitions = append(m.transitions, change)
		}
	}
	return true
}

func (p antigravityProto) transition() antigravityTransition {
	var change antigravityTransition
	for len(p) > 0 {
		n, b, v := p.next()
		switch n {
		case 0:
			return antigravityTransition{}
		case 1:
			change.status = v
		case 2:
			change.at = b.timestamp()
		}
	}
	return change
}

func (p antigravityProto) timestamp() time.Time {
	var seconds, nanos uint64
	for len(p) > 0 {
		n, b, v := p.next()
		if b != nil {
			return time.Time{}
		}
		switch n {
		case 1:
			seconds = v
		case 2:
			nanos = v
		default:
			return time.Time{}
		}
	}
	if seconds == 0 || seconds > 253402300799 || nanos >= 1e9 {
		return time.Time{}
	}
	return time.Unix(int64(seconds), int64(nanos))
}

type antigravityProto []byte

// next returns field zero for malformed or unsupported wire data. The
// supported metadata uses length-delimited messages/strings and varints.
func (p *antigravityProto) next() (protowire.Number, antigravityProto, uint64) {
	field, typ, n := protowire.ConsumeTag(*p)
	if n < 0 || !field.IsValid() {
		return 0, nil, 0
	}
	data := (*p)[n:]
	var b []byte
	var v uint64
	switch typ {
	case protowire.BytesType:
		b, n = protowire.ConsumeBytes(data)
	case protowire.VarintType:
		v, n = protowire.ConsumeVarint(data)
	default:
		return 0, nil, 0
	}
	if n < 0 {
		return 0, nil, 0
	}
	*p = data[n:]
	return field, b, v
}
