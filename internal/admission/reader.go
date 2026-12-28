package admission

import (
	"context"
	"io"
	"net/http"
)

// ReadBody reads a MaxBytesReader under a caller-owned reservation. The
// callback sets absolute capacities, including both buffers during a copy.
// The caller supplies the read deadline and releases the reservation even on
// error. A failed allocation returns the retained prefix without the one
// lookahead byte that proved growth was necessary.
func ReadBody(ctx context.Context, r io.Reader, declared, limit int64, reserve func(peak, retained int64) error) ([]byte, error) {
	return readBody(ctx, r, declared, limit, 2, reserve)
}

// ReadResponse grows toward an already accounted Content-Length in fewer
// copies. The first allocation is still at most 4 KiB. This never changes
// the tighter growth rule for incoming uploads or unknown-length bodies.
func ReadResponse(ctx context.Context, r io.Reader, declared, limit int64) ([]byte, error) {
	return readBody(ctx, r, declared, limit, 4, func(peak, retained int64) error {
		// Include raw bytes, decoder view, normalized output and encoding scratch.
		span := max(declared, retained)
		Observe(ctx, peak, max(0, times(span, 4)-peak))
		return nil
	})
}

func readBody(ctx context.Context, r io.Reader, declared, limit, largeFactor int64, reserve func(peak, retained int64) error) ([]byte, error) {
	limit = max(0, limit)
	if declared > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	var raw []byte
	emptyReads := 0
	for {
		if err := ctx.Err(); err != nil {
			return raw, err
		}
		if len(raw) == cap(raw) {
			// An unknown-length request may fill even the last probe byte
			// and return EOF separately. Do not charge another buffer just
			// to learn that the body has already ended.
			var lookahead [1]byte
			var n int
			var readErr error
			if len(raw) > 0 {
				n, readErr = r.Read(lookahead[:])
				if n == 0 {
					if readErr == io.EOF {
						return raw, ctx.Err()
					}
					if readErr != nil {
						return raw, readErr
					}
					emptyReads++
					if emptyReads >= 100 {
						return raw, io.ErrNoProgress
					}
					continue
				}
				if int64(len(raw)) >= limit {
					return raw, &http.MaxBytesError{Limit: limit}
				}
				emptyReads = 0
			}
			next := nextBodyCapacity(int64(cap(raw)), declared, limit, largeFactor)
			var err error
			raw, err = resizeBody(ctx, raw, next, reserve)
			if err != nil {
				return raw, err
			}
			if n != 0 {
				raw = append(raw, lookahead[0])
				if readErr == io.EOF {
					return raw, ctx.Err()
				}
				if readErr != nil {
					return raw, readErr
				}
			}
		}
		// Keep the last byte for a separate probe. A full data read with
		// nil error can be followed by EOF, which needs no larger buffer.
		// If the probe returns data it stays in raw even on a failed resize.
		end := cap(raw) - 1
		if len(raw) == end {
			end++
		}
		n, err := r.Read(raw[len(raw):end:end])
		raw = raw[:len(raw)+n]
		if int64(len(raw)) > limit {
			return raw[:limit], &http.MaxBytesError{Limit: limit}
		}
		if err == io.EOF {
			// Keep charging the actual capacity. An optional trim would need
			// another peak reservation after an otherwise successful upload.
			return raw, ctx.Err()
		}
		if err != nil {
			return raw, err
		}
		if n > 0 {
			emptyReads = 0
		} else {
			emptyReads++
			if emptyReads >= 100 {
				return raw, io.ErrNoProgress
			}
		}
	}
}

func nextBodyCapacity(held, declared, limit, largeFactor int64) int64 {
	// Include the usual extra byte beyond the hint and the dedicated
	// probe. At the wire limit only the probe is needed.
	if declared <= 0 || held > declared {
		return min(limit, max(512, 2*(held-2))+1) + 1
	}
	// Work backwards from the hint so the final allocation fits exactly.
	// Keep the fast path for small bodies. Beyond 2 MiB, declared
	// uploads can claim at most twice the data received after 4 KiB.
	factor := int64(8)
	if declared > 2<<20 {
		factor = largeFactor
	}
	ceiling := max(4<<10, factor*held)
	for declared >= ceiling-1 {
		declared /= factor
	}
	return min(limit, declared+1) + 1
}

func resizeBody(ctx context.Context, raw []byte, capacity int64, reserve func(int64, int64) error) ([]byte, error) {
	old := int64(cap(raw))
	if err := reserve(old+capacity, capacity); err != nil {
		return raw, err
	}
	if err := ctx.Err(); err != nil {
		return raw, err
	}
	next := make([]byte, len(raw), capacity)
	copy(next, raw)
	if old > 0 {
		if err := reserve(capacity, capacity); err != nil {
			return next, err
		}
	}
	return next, ctx.Err()
}
