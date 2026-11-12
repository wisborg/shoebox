package media

import "testing"

// A photo of an iPhone's size: about 2.3 s on one core of an M-series
// Mac when written. A first album of a hundred photos takes minutes; the
// whole collection, on every core, hours (docs/plan.md expects hours).
func BenchmarkProcess12MP(b *testing.B) {
	path := writeJPEG(b, b.TempDir(), "big.jpg", marked(4032, 3024), 6, nil)
	b.ResetTimer()
	for range b.N {
		if _, err := Process(b.Context(), path); err != nil {
			b.Fatal(err)
		}
	}
}
