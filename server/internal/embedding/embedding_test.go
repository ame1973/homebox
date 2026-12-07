package embedding_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"

	"homebox/internal/embedding"
)

func binding() embedding.Binding {
	return embedding.Binding{
		Model:  embedding.Model{Key: "image/model\x00😀", ID: "model-1", Revision: "rev-1", PreprocessVersion: "prep-1", Dimension: 3, SHA256: strings.Repeat("a", 64)},
		Source: embedding.Source{Kind: embedding.SourceMedia, MediaID: "media/家\x00", SHA256: strings.Repeat("b", 64)},
	}
}

func TestNormalizedFloat32RoundTripAndInputOwnership(t *testing.T) {
	original := []float32{0.6, 0.8, math.Float32frombits(0x80000000)}
	claim := binding()
	value, err := embedding.New(claim, claim, original)
	if err != nil {
		t.Fatal(err)
	}
	original[0] = 123
	if value.Binding() != claim {
		t.Fatal("validated vector lost its exact source and model binding")
	}
	want := []byte{0x9a, 0x99, 0x19, 0x3f, 0xcd, 0xcc, 0x4c, 0x3f, 0x00, 0x00, 0x00, 0x80}
	encoded, err := value.Bytes()
	if err != nil || !bytes.Equal(encoded, want) {
		t.Fatal("float32 bytes did not retain their exact little-endian representation", encoded, err)
	}
	decoded, err := embedding.Decode(claim, claim, encoded)
	if err != nil || decoded.Binding() != claim {
		t.Fatal("valid encoded vector did not round-trip", err)
	}
	encoded[0] ^= 0xff
	again, err := decoded.Bytes()
	if err != nil || !bytes.Equal(again, want) {
		t.Fatal("caller-owned bytes changed a validated vector", again, err)
	}
	returned := decoded.Binding()
	returned.Model.Key = "changed"
	if decoded.Binding() != claim {
		t.Fatal("caller changed an already bound model")
	}
}

func TestVectorRejectsInvalidMetadataAndUnmatchedSourceClaims(t *testing.T) {
	valid := binding()
	for _, test := range []struct {
		name   string
		mutate func(*embedding.Binding)
	}{
		{"empty key", func(b *embedding.Binding) { b.Model.Key = "" }},
		{"oversized key", func(b *embedding.Binding) { b.Model.Key = strings.Repeat("😀", 257) }},
		{"invalid key UTF-8", func(b *embedding.Binding) { b.Model.Key = string([]byte{0xff}) }},
		{"empty model ID", func(b *embedding.Binding) { b.Model.ID = "" }},
		{"oversized model ID", func(b *embedding.Binding) { b.Model.ID = strings.Repeat("家", 129) }},
		{"invalid model ID UTF-8", func(b *embedding.Binding) { b.Model.ID = string([]byte{0xff}) }},
		{"empty revision", func(b *embedding.Binding) { b.Model.Revision = "" }},
		{"oversized revision", func(b *embedding.Binding) { b.Model.Revision = strings.Repeat("x", 129) }},
		{"invalid preprocessing UTF-8", func(b *embedding.Binding) { b.Model.PreprocessVersion = string([]byte{0xff}) }},
		{"empty preprocessing", func(b *embedding.Binding) { b.Model.PreprocessVersion = "" }},
		{"zero dimension", func(b *embedding.Binding) { b.Model.Dimension = 0 }},
		{"negative dimension", func(b *embedding.Binding) { b.Model.Dimension = -1 }},
		{"oversized dimension", func(b *embedding.Binding) { b.Model.Dimension = 4097 }},
		{"uppercase model digest", func(b *embedding.Binding) { b.Model.SHA256 = strings.Repeat("A", 64) }},
		{"short model digest", func(b *embedding.Binding) { b.Model.SHA256 = strings.Repeat("a", 63) }},
		{"unknown source kind", func(b *embedding.Binding) { b.Source.Kind = "unknown" }},
		{"query with media ID", func(b *embedding.Binding) { b.Source.Kind = embedding.SourceQuery }},
		{"empty media ID", func(b *embedding.Binding) { b.Source.MediaID = "" }},
		{"oversized media ID", func(b *embedding.Binding) { b.Source.MediaID = strings.Repeat("😀", 129) }},
		{"invalid media UTF-8", func(b *embedding.Binding) { b.Source.MediaID = string([]byte{0xff}) }},
		{"invalid source digest", func(b *embedding.Binding) { b.Source.SHA256 = strings.Repeat("z", 64) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := valid
			test.mutate(&invalid)
			if _, err := embedding.New(invalid, invalid, []float32{0.6, 0.8, 0}); !errors.Is(err, embedding.ErrInvalidBinding) {
				t.Fatal("invalid binding was accepted", err)
			}
			if _, err := embedding.Decode(invalid, invalid, nil); !errors.Is(err, embedding.ErrInvalidBinding) {
				t.Fatal("invalid encoded binding was accepted", err)
			}
		})
	}
	invalidExpected := valid
	invalidExpected.Model.Key = ""
	if _, err := embedding.New(valid, invalidExpected, []float32{0.6, 0.8, 0}); !errors.Is(err, embedding.ErrInvalidBinding) {
		t.Fatal("invalid expected model identity was accepted", err)
	}
	for _, mutate := range []func(*embedding.Binding){
		func(b *embedding.Binding) { b.Source.Kind, b.Source.MediaID = embedding.SourceQuery, "" },
		func(b *embedding.Binding) { b.Model.Key = "different-key" },
		func(b *embedding.Binding) { b.Model.ID = "different-model" },
		func(b *embedding.Binding) { b.Model.Revision = "different-revision" },
		func(b *embedding.Binding) { b.Model.PreprocessVersion = "different-preprocessing" },
		func(b *embedding.Binding) { b.Model.SHA256 = strings.Repeat("c", 64) },
		func(b *embedding.Binding) { b.Model.Dimension = 2 },
		func(b *embedding.Binding) { b.Source.MediaID = "different-media" },
		func(b *embedding.Binding) { b.Source.SHA256 = strings.Repeat("d", 64) },
	} {
		expected := valid
		mutate(&expected)
		if _, err := embedding.New(valid, expected, []float32{0.6, 0.8, 0}); !errors.Is(err, embedding.ErrBindingMismatch) {
			t.Fatal("a vector was rebound to a different expected source or model", err)
		}
		if _, err := embedding.Decode(valid, expected, nil); !errors.Is(err, embedding.ErrBindingMismatch) {
			t.Fatal("encoded bytes bypassed the original binding", err)
		}
	}
}

func TestVectorRejectsInvalidDimensionsNonfiniteComponentsAndNorms(t *testing.T) {
	claim := binding()
	for _, vector := range [][]float32{
		nil, {}, {1}, {1, 0}, {1, 0, 0, 0}, {0, 0, 0}, {1.001, 0, 0}, {0.999, 0, 0},
		{float32(math.NaN()), 0, 0}, {float32(math.Inf(1)), 0, 0}, {float32(math.Inf(-1)), 0, 0},
		{math.MaxFloat32, 0, 0}, {math.SmallestNonzeroFloat32, 0, 0},
	} {
		if _, err := embedding.New(claim, claim, vector); !errors.Is(err, embedding.ErrInvalidVector) {
			t.Fatal("invalid vector was accepted", vector, err)
		}
	}
	for _, raw := range [][]byte{nil, {}, make([]byte, 11), make([]byte, 13), make([]byte, 12)} {
		if _, err := embedding.Decode(claim, claim, raw); !errors.Is(err, embedding.ErrInvalidVector) {
			t.Fatal("invalid encoded vector was accepted", len(raw), err)
		}
	}
	for _, bits := range []uint32{0x7f800000, 0xff800000, 0x7fc00001} {
		raw := make([]byte, 12)
		binary.LittleEndian.PutUint32(raw, bits)
		if _, err := embedding.Decode(claim, claim, raw); !errors.Is(err, embedding.ErrInvalidVector) {
			t.Fatal("nonfinite stored component was accepted", bits, err)
		}
	}
	if _, err := embedding.New(claim, claim, []float32{1.00005, 0, 0}); err != nil {
		t.Fatal("float32 roundoff within the documented norm tolerance was rejected", err)
	}
	big := binding()
	big.Model.Dimension = 4096
	values := make([]float32, big.Model.Dimension)
	values[len(values)-1] = 1
	if _, err := embedding.New(big, big, values); err != nil {
		t.Fatal("maximum supported normalized dimension was rejected", err)
	}
	if _, err := (embedding.Vector{}).Bytes(); !errors.Is(err, embedding.ErrInvalidVector) {
		t.Fatal("zero vector produced bytes", err)
	}
}

func TestCosineRequiresExactModelIdentityButAllowsDifferentSources(t *testing.T) {
	first := binding()
	left, err := embedding.New(first, first, []float32{0.6, 0.8, 0})
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.Source = embedding.Source{Kind: embedding.SourceMedia, MediaID: "other-image", SHA256: strings.Repeat("c", 64)}
	right, err := embedding.New(second, second, []float32{0.8, 0.6, 0})
	if err != nil {
		t.Fatal(err)
	}
	score, err := embedding.Cosine(left, right)
	if err != nil || math.Abs(score-0.96) > 1e-7 {
		t.Fatal("compatible image vectors did not produce their cosine", score, err)
	}
	for _, mutate := range []func(*embedding.Binding){
		func(b *embedding.Binding) { b.Model.Key = "other-key" },
		func(b *embedding.Binding) { b.Model.ID = "other-model" },
		func(b *embedding.Binding) { b.Model.Revision = "other-revision" },
		func(b *embedding.Binding) { b.Model.PreprocessVersion = "other-preprocessing" },
		func(b *embedding.Binding) { b.Model.SHA256 = strings.Repeat("f", 64) },
	} {
		other := second
		mutate(&other)
		value, err := embedding.New(other, other, []float32{0.8, 0.6, 0})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = embedding.Cosine(left, value); !errors.Is(err, embedding.ErrIncompatibleModel) {
			t.Fatal("different model identities were compared", err)
		}
	}
	other := second
	other.Model.Dimension = 2
	value, err := embedding.New(other, other, []float32{1, 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = embedding.Cosine(left, value); !errors.Is(err, embedding.ErrIncompatibleModel) {
		t.Fatal("different dimensions were compared", err)
	}
	if _, err = embedding.Cosine(left, embedding.Vector{}); !errors.Is(err, embedding.ErrInvalidVector) {
		t.Fatal("an uninitialized vector was compared", err)
	}
}

func TestQueryVectorsDoNotRequireAnInventedMediaIDOrDigest(t *testing.T) {
	stored := binding()
	image, err := embedding.New(stored, stored, []float32{0.6, 0.8, 0})
	if err != nil {
		t.Fatal(err)
	}
	query := stored
	query.Source = embedding.Source{Kind: embedding.SourceQuery}
	vector, err := embedding.New(query, query, []float32{0.8, 0.6, 0})
	if err != nil || vector.Binding() != query {
		t.Fatal("a vector-only query was forced to invent a Media source", err)
	}
	score, err := embedding.Cosine(image, vector)
	if err != nil || math.Abs(score-0.96) > 1e-7 {
		t.Fatal("a compatible query could not be compared with a stored image", score, err)
	}
	query.Source.SHA256 = strings.Repeat("d", 64)
	if _, err = embedding.New(query, query, []float32{0.8, 0.6, 0}); err != nil {
		t.Fatal("a query could not retain its supplied source digest", err)
	}
	query.Source.SHA256 = strings.Repeat("D", 64)
	if _, err = embedding.New(query, query, []float32{0.8, 0.6, 0}); !errors.Is(err, embedding.ErrInvalidBinding) {
		t.Fatal("an invalid query digest was accepted", err)
	}
}

func TestCosineReturnsBoundedUnroundedScores(t *testing.T) {
	claim := binding()
	for _, test := range []struct {
		left, right []float32
		want        float64
	}{
		{[]float32{1, 0, 0}, []float32{1, 0, 0}, 1},
		{[]float32{1, 0, 0}, []float32{-1, 0, 0}, -1},
		{[]float32{1, 0, 0}, []float32{0, 1, 0}, 0},
		{[]float32{1.00005, 0, 0}, []float32{0.99995, 0, 0}, 1},
	} {
		left, err := embedding.New(claim, claim, test.left)
		if err != nil {
			t.Fatal(err)
		}
		right, err := embedding.New(claim, claim, test.right)
		if err != nil {
			t.Fatal(err)
		}
		score, err := embedding.Cosine(left, right)
		if err != nil || score < -1 || score > 1 || math.Abs(score-test.want) > 1e-14 {
			t.Fatal("cosine was unbounded or treated normalized roundoff as a probability", score, err)
		}
	}
}

func TestValidatedVectorsCanBeReadConcurrently(t *testing.T) {
	claim := binding()
	vector, err := embedding.New(claim, claim, []float32{0.6, 0.8, 0})
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 100; j++ {
				encoded, err := vector.Bytes()
				score, scoreErr := embedding.Cosine(vector, vector)
				if err != nil || scoreErr != nil || len(encoded) != 12 || math.Abs(score-1) > 1e-14 {
					t.Error("concurrent vector read changed the validated result")
					return
				}
			}
		}()
	}
	workers.Wait()
}

func FuzzDecode(f *testing.F) {
	f.Add(3, []byte{0, 0, 128, 63, 0, 0, 0, 0, 0, 0, 0, 128})
	f.Add(1, []byte{0, 0, 128, 191})
	f.Add(0, []byte{})
	f.Add(4097, []byte{0, 0, 128, 63})
	f.Fuzz(func(t *testing.T, dimension int, raw []byte) {
		if len(raw) > 4*4096+1 {
			t.Skip()
		}
		claim := binding()
		claim.Model.Dimension = dimension
		vector, err := embedding.Decode(claim, claim, raw)
		if err != nil {
			return
		}
		encoded, err := vector.Bytes()
		if err != nil || !bytes.Equal(encoded, raw) {
			t.Fatal("accepted bytes did not round-trip exactly")
		}
		score, err := embedding.Cosine(vector, vector)
		if err != nil || score < -1 || score > 1 || math.Abs(score-1) > 1e-12 {
			t.Fatal("accepted vector did not have a bounded self-cosine")
		}
	})
}
