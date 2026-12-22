package tpl

import (
	"bytes"
	"errors"
	"io"
	"math"
	"net/url"
	"strings"
	"testing"
)

func TestWriterZeroValueAndModes(t *testing.T) {
	var zero Writer
	zero.Raw("hello ")
	zero.HTML("<world>")
	if zero.Err() != nil {
		t.Fatalf("Err() = %v", zero.Err())
	}
	if got, want := zero.Len(), len("hello &lt;world&gt;"); got != want {
		t.Fatalf("Len() = %d, want %d", got, want)
	}
	if got, want := zero.String(), "hello &lt;world&gt;"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	if got, want := string(zero.Bytes()), "hello &lt;world&gt;"; got != want {
		t.Fatalf("Bytes() = %q, want %q", got, want)
	}
	zero.Reset()
	if len(zero.Bytes()) != 0 {
		t.Fatalf("len(Bytes()) after Reset = %d, want 0", len(zero.Bytes()))
	}
	// Release on zero-value Writer must be a safe no-op.
	zero.Release()
}

func TestWriterPrimitives(t *testing.T) {
	render := func(w *Writer) {
		w.Int(-42)
		w.Raw(" ")
		w.Int(int64(math.MinInt64))
		w.Raw(" ")
		w.Int(int64(math.MaxInt64))
		w.Raw(" ")
		w.Uint(uint(42))
		w.Raw(" ")
		w.Uint(uint64(math.MaxUint64))
		w.Raw(" ")
		w.Bool(true)
		w.Raw(" ")
		w.Bool(false)
		w.Raw(" ")
		w.Float(3.25)
		w.Raw(" ")
		w.Float(1e20)
		w.Raw(" ")
		w.Float(float32(1.5))
	}

	const want = "-42 -9223372036854775808 9223372036854775807 42 18446744073709551615 true false 3.25 1e+20 1.5"

	mem := Acquire()
	defer mem.Release()
	render(mem)
	if got := mem.String(); got != want {
		t.Fatalf("in-memory = %q, want %q", got, want)
	}

	for _, chunkSize := range []int{8, 16, 24, 64} {
		var dst bytes.Buffer
		sw := newStreamWriter(&dst, chunkSize)
		render(sw)
		if err := sw.Flush(); err != nil {
			t.Fatalf("chunk=%d Flush() = %v", chunkSize, err)
		}
		if got := dst.String(); got != want {
			t.Fatalf("chunk=%d output = %q, want %q", chunkSize, got, want)
		}
		if cap(sw.b) > chunkSize {
			t.Fatalf("chunk=%d cap(b) grew to %d, want <= %d", chunkSize, cap(sw.b), chunkSize)
		}
	}
}

func TestWriterFloatQueryRoundTrip(t *testing.T) {
	for _, v := range []float64{0, -1.5, 3.25, 1e20, 1e-12, math.NaN(), math.Inf(1), math.Inf(-1)} {
		var w Writer
		w.Raw("q=")
		w.FloatQuery(v)

		vals, err := url.ParseQuery(w.String())
		if err != nil {
			t.Fatalf("ParseQuery(%q) failed: %v", w.String(), err)
		}
		var wantBuf Writer
		wantBuf.Float(v)
		if got, want := vals.Get("q"), wantBuf.String(); got != want {
			t.Fatalf("FloatQuery(%v): raw=%q parsed=%q, want %q", v, w.String(), got, want)
		}
	}

	var w Writer
	w.Raw("q=")
	w.FloatQuery(float32(1e20))
	vals, err := url.ParseQuery(w.String())
	if err != nil {
		t.Fatalf("ParseQuery(%q) failed: %v", w.String(), err)
	}
	if got, want := vals.Get("q"), "1e+20"; got != want {
		t.Fatalf("FloatQuery(float32(1e20)) parsed=%q, want %q", got, want)
	}
}

func TestStreamingParityAtChunkBoundaries(t *testing.T) {
	// Exercise remaining space of 0, 1, and 2 bytes before every write/escape kind,
	// plus long runs of special characters and a large byte slice.
	largeRaw := bytes.Repeat([]byte("<b>chunk</b>"), 20) // 240 bytes
	allAmp := strings.Repeat("&", 100)
	allSpecialURL := strings.Repeat("a/b&c ", 40)

	for _, chunkSize := range []int{8, 16, 32, 64} {
		for _, rem := range []int{0, 1, 2} {
			padLen := chunkSize - rem
			pad := strings.Repeat("x", padLen)

			ops := []struct {
				name string
				fn   func(*Writer)
			}{
				{"int64_min", func(w *Writer) { w.Raw(pad); w.Int(int64(math.MinInt64)) }},
				{"uint64_max", func(w *Writer) { w.Raw(pad); w.Uint(uint64(math.MaxUint64)) }},
				{"float", func(w *Writer) { w.Raw(pad); w.Float(1.2345678901234567e+20) }},
				{"float_query", func(w *Writer) { w.Raw(pad); w.FloatQuery(1e20) }},
				{"html_amp", func(w *Writer) { w.Raw(pad); w.HTML("&<>\"'") }},
				{"html_long_amp", func(w *Writer) { w.Raw(pad); w.HTML(allAmp) }},
				{"html_bytes_long_amp", func(w *Writer) { w.Raw(pad); w.HTML([]byte(allAmp)) }},
				{"url_path", func(w *Writer) { w.Raw(pad); w.URLPath(allSpecialURL) }},
				{"url_query", func(w *Writer) { w.Raw(pad); w.URLQuery(allSpecialURL) }},
				{"url_frag", func(w *Writer) { w.Raw(pad); w.URLFrag("a b+c/d?x&y#%'") }},
				{"large_raw_bytes", func(w *Writer) { w.Raw(pad); w.Raw(largeRaw); w.Raw("tail") }},
				{"long_raw_string", func(w *Writer) { w.Raw(pad); w.Raw(string(largeRaw)); w.Raw("tail") }},
			}

			for _, op := range ops {
				var mem Writer
				op.fn(&mem)

				var dst bytes.Buffer
				sw := newStreamWriter(&dst, chunkSize)
				op.fn(sw)
				if err := sw.Flush(); err != nil {
					t.Fatalf("chunk=%d rem=%d %s Flush() = %v", chunkSize, rem, op.name, err)
				}
				if got, want := dst.String(), mem.String(); got != want {
					t.Fatalf("chunk=%d rem=%d %s mismatch:\ngot:  %q\nwant: %q", chunkSize, rem, op.name, got, want)
				}
				if cap(sw.b) > chunkSize {
					t.Fatalf("chunk=%d rem=%d %s cap(b)=%d grew above %d", chunkSize, rem, op.name, cap(sw.b), chunkSize)
				}
			}
		}
	}
}

func TestWriterErrorAndLifecycleSemantics(t *testing.T) {
	t.Run("release_never_flushes", func(t *testing.T) {
		var dst bytes.Buffer
		w := AcquireStream(&dst)
		w.Raw("unflushed")
		w.Release()
		if dst.Len() != 0 {
			t.Fatalf("Release flushed %d bytes to dst, want 0", dst.Len())
		}
	})

	t.Run("error_mid_long_string_stops_further_writes", func(t *testing.T) {
		wantErr := errors.New("boom")
		fw := &failAfterWriter{limit: 1, err: wantErr}
		w := newStreamWriter(fw, 16)
		w.Raw(strings.Repeat("a", 64))
		w.Raw("more")
		if !errors.Is(w.Err(), wantErr) {
			t.Fatalf("Err() = %v, want %v", w.Err(), wantErr)
		}
		if !errors.Is(w.Flush(), wantErr) {
			t.Fatalf("Flush() = %v, want %v", w.Flush(), wantErr)
		}
		if fw.calls != 2 {
			t.Fatalf("Write calls = %d, want 2 (1 ok + 1 fail)", fw.calls)
		}
	})

	t.Run("short_write_without_error_becomes_ErrShortWrite", func(t *testing.T) {
		sw := newStreamWriter(shortWriter{}, 16)
		sw.Raw("hello")
		if err := sw.Flush(); !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("Flush() = %v, want io.ErrShortWrite", err)
		}
		if err := sw.Err(); !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("Err() = %v, want io.ErrShortWrite", err)
		}

		mem := Acquire()
		defer mem.Release()
		mem.Raw("hello")
		if _, err := mem.WriteTo(shortWriter{}); !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("WriteTo() = %v, want io.ErrShortWrite", err)
		}
	})

	t.Run("errored_writer_returned_to_pool_recovers_cleanly", func(t *testing.T) {
		wantErr := errors.New("broken pipe")
		err := WriteStream(&failAfterWriter{limit: 0, err: wantErr}, func(w *Writer, _ struct{}) {
			w.Raw(strings.Repeat("x", defaultBufCap+10))
		}, struct{}{})
		if !errors.Is(err, wantErr) {
			t.Fatalf("WriteStream() = %v, want %v", err, wantErr)
		}

		var dst bytes.Buffer
		err = WriteStream(&dst, func(w *Writer, s string) {
			w.HTML(s)
		}, "ok & clean")
		if err != nil {
			t.Fatalf("subsequent WriteStream() = %v", err)
		}
		if got, want := dst.String(), "ok &amp; clean"; got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})

	t.Run("separate_pools_isolate_large_memory_and_stream", func(t *testing.T) {
		// Grow an in-memory writer to 64 KiB (< 256 KiB cap) and return it to memoryPool.
		mem := Acquire()
		mem.Raw(strings.Repeat("m", 64<<10))
		memCap := cap(mem.b)
		mem.Release()
		if memCap < 64<<10 {
			t.Fatalf("expected memory buffer cap >= 64 KiB, got %d", memCap)
		}

		// Streaming pool must still hand out exact defaultBufCap (16 KiB) buffers.
		var dst bytes.Buffer
		sw := AcquireStream(&dst)
		defer sw.Release()
		if cap(sw.b) != defaultBufCap {
			t.Fatalf("stream buffer cap = %d, want %d", cap(sw.b), defaultBufCap)
		}
	})

	t.Run("nil_stream_writer_returns_ErrNilWriter", func(t *testing.T) {
		sw := AcquireStream(nil)
		sw.Raw("dropped")
		if err := sw.Err(); !errors.Is(err, ErrNilWriter) {
			t.Fatalf("Err() = %v, want ErrNilWriter", err)
		}
		if err := sw.Flush(); !errors.Is(err, ErrNilWriter) {
			t.Fatalf("Flush() = %v, want ErrNilWriter", err)
		}
		// Reset on a nil-destination stream writer must preserve ErrNilWriter.
		sw.Reset()
		sw.Raw("still dropped")
		if sw.Len() != 0 {
			t.Fatalf("Len() after Reset on nil stream = %d, want 0", sw.Len())
		}
		if err := sw.Err(); !errors.Is(err, ErrNilWriter) {
			t.Fatalf("Err() after Reset = %v, want ErrNilWriter", err)
		}
		if err := sw.Flush(); !errors.Is(err, ErrNilWriter) {
			t.Fatalf("Flush() after Reset = %v, want ErrNilWriter", err)
		}
		sw.Release()

		err := WriteStream(nil, func(w *Writer, s string) { w.Raw(s) }, "hi")
		if !errors.Is(err, ErrNilWriter) {
			t.Fatalf("WriteStream(nil) = %v, want ErrNilWriter", err)
		}

		// Reset on an in-memory writer clears a prior WriteTo(nil) error.
		mem := Acquire()
		defer mem.Release()
		mem.Raw("hello")
		if _, err := mem.WriteTo(nil); !errors.Is(err, ErrNilWriter) {
			t.Fatalf("WriteTo(nil) = %v, want ErrNilWriter", err)
		}
		mem.Reset()
		if mem.Err() != nil {
			t.Fatalf("Err() after memory Reset = %v, want nil", mem.Err())
		}
		mem.Raw("recovered")
		if got := mem.String(); got != "recovered" {
			t.Fatalf("String() after memory Reset = %q, want %q", got, "recovered")
		}
	})

	t.Run("render_string_returns_independent_copy", func(t *testing.T) {
		s1 := RenderString(func(w *Writer, v string) { w.HTML(v) }, "first")
		s2 := RenderString(func(w *Writer, v string) { w.HTML(v) }, "second")
		if s1 != "first" || s2 != "second" {
			t.Fatalf("s1=%q s2=%q, want first/second", s1, s2)
		}
	})

	t.Run("large_byte_slice_streams_directly_in_one_write", func(t *testing.T) {
		big := bytes.Repeat([]byte("a"), 128<<10)
		for _, tc := range []struct {
			name string
			fn   func(*Writer)
		}{
			{"[]byte", func(w *Writer) { w.Raw(big) }},
			{"HTMLBytes", func(w *Writer) { w.Raw(HTMLBytes(big)) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var dst countingWriter
				sw := AcquireStream(&dst)
				tc.fn(sw)
				if err := sw.Flush(); err != nil {
					t.Fatalf("Flush() = %v", err)
				}
				sw.Release()
				if dst.calls != 1 || dst.n != len(big) {
					t.Fatalf("calls=%d n=%d, want calls=1 n=%d", dst.calls, dst.n, len(big))
				}
			})
		}
	})
}

type countingWriter struct {
	calls int
	n     int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.calls++
	c.n += len(p)
	return len(p), nil
}

type failAfterWriter struct {
	limit int
	calls int
	err   error
}

func (f *failAfterWriter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls > f.limit {
		return 0, f.err
	}
	return len(p), nil
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return len(p) - 1, nil
}
