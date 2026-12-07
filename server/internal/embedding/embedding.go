// Package embedding validates and compares bounded normalized image vectors.
// A matching caller-supplied binding is not proof of model or image provenance.
package embedding

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"unicode/utf8"
)

const (
	MaxDimension  = 4096
	NormTolerance = 1e-4
	SourceMedia   = "media"
	SourceQuery   = "query"
)

var (
	ErrInvalidBinding    = errors.New("invalid embedding binding")
	ErrBindingMismatch   = errors.New("embedding binding differs from the expected model or source")
	ErrInvalidVector     = errors.New("invalid normalized embedding vector")
	ErrIncompatibleModel = errors.New("embedding model identities differ")
)

// Model identifies the complete model interpretation of a vector. SHA256 is the
// claimed model artifact digest, not verification that an artifact exists.
type Model struct {
	Key               string
	ID                string
	Revision          string
	PreprocessVersion string
	Dimension         int
	SHA256            string
}

// Source distinguishes a retained Media image from an unpersisted query. Query
// vectors may omit a digest when no source image was supplied. Callers must
// independently check every claimed source and any bytes they rely on.
type Source struct {
	Kind    string
	MediaID string
	SHA256  string
}

type Binding struct {
	Model  Model
	Source Source
}

// Vector owns its validated components and binding. It exposes no mutable slice.
type Vector struct {
	binding     Binding
	components  []float32
	normSquared float64
}

func validText(value string, max int) bool {
	return len(value) > 0 && len(value) <= 4*max && utf8.ValidString(value) && utf8.RuneCountInString(value) <= max
}

func validSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validBinding(binding Binding) bool {
	model, source := binding.Model, binding.Source
	validSource := source.Kind == SourceMedia && validText(source.MediaID, 128) && validSHA256(source.SHA256) ||
		source.Kind == SourceQuery && source.MediaID == "" && (source.SHA256 == "" || validSHA256(source.SHA256))
	return validText(model.Key, 256) && validText(model.ID, 128) && validText(model.Revision, 128) &&
		validText(model.PreprocessVersion, 128) && model.Dimension >= 1 && model.Dimension <= MaxDimension &&
		validSHA256(model.SHA256) && validSource
}

func checkBinding(claim, expected Binding) error {
	if !validBinding(claim) || !validBinding(expected) {
		return ErrInvalidBinding
	}
	if claim != expected {
		return ErrBindingMismatch
	}
	return nil
}

func checkedVector(binding Binding, owned []float32) (Vector, error) {
	// At most 4096 finite float32 squares cannot overflow a float64 sum.
	var sum float64
	for _, component := range owned {
		value := float64(component)
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return Vector{}, ErrInvalidVector
		}
		sum += value * value
	}
	if math.Abs(math.Sqrt(sum)-1) > NormTolerance {
		return Vector{}, ErrInvalidVector
	}
	return Vector{binding: binding, components: owned, normSquared: sum}, nil
}

// New copies a normalized float32 vector after matching its claim to the
// caller's expected model and source. The caller must own input during the call.
func New(claim, expected Binding, components []float32) (Vector, error) {
	if err := checkBinding(claim, expected); err != nil {
		return Vector{}, err
	}
	if len(components) != claim.Model.Dimension {
		return Vector{}, ErrInvalidVector
	}
	return checkedVector(claim, slices.Clone(components))
}

// Decode accepts only exact-length little-endian IEEE-754 float32 bytes. Legacy
// bytes without independently established encoding and source binding are not
// made trustworthy by this parser. The caller must own encoded during the call.
func Decode(claim, expected Binding, encoded []byte) (Vector, error) {
	if err := checkBinding(claim, expected); err != nil {
		return Vector{}, err
	}
	if len(encoded) != 4*claim.Model.Dimension {
		return Vector{}, ErrInvalidVector
	}
	components := make([]float32, claim.Model.Dimension)
	for i := range components {
		components[i] = math.Float32frombits(binary.LittleEndian.Uint32(encoded[4*i:]))
	}
	return checkedVector(claim, components)
}

// Binding returns a copy of the caller-supplied claim, not provenance evidence.
func (vector Vector) Binding() Binding { return vector.binding }

func (vector Vector) valid() bool {
	return vector.binding.Model.Dimension >= 1 && len(vector.components) == vector.binding.Model.Dimension && vector.normSquared > 0
}

// Bytes returns a fresh copy in the explicit encoding used by Decode.
func (vector Vector) Bytes() ([]byte, error) {
	if !vector.valid() {
		return nil, ErrInvalidVector
	}
	encoded := make([]byte, 4*len(vector.components))
	for i, component := range vector.components {
		binary.LittleEndian.PutUint32(encoded[4*i:], math.Float32bits(component))
	}
	return encoded, nil
}

// Cosine compares only exactly matching model interpretations. Different images
// may have different source digests; each source must be independently checked.
func Cosine(first, second Vector) (float64, error) {
	if !first.valid() || !second.valid() {
		return 0, ErrInvalidVector
	}
	if first.binding.Model != second.binding.Model {
		return 0, ErrIncompatibleModel
	}
	var dot float64
	for i, component := range first.components {
		dot += float64(component) * float64(second.components[i])
	}
	score := dot / (math.Sqrt(first.normSquared) * math.Sqrt(second.normSquared))
	// Cauchy-Schwarz bounds the mathematical result; clamp floating-point roundoff.
	return max(-1, min(1, score)), nil
}
