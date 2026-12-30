package encoding

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"testing"
)

// --------------------------------------------------------------------------
// WebP test fixtures
// --------------------------------------------------------------------------

func put24(dst []byte, v uint32) {
	dst[0] = byte(v)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v >> 16)
}

func testChunk(fourcc string, payload []byte) []byte {
	out := make([]byte, 0, 8+len(payload)+1)
	out = append(out, fourcc...)
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(payload)))
	out = append(out, size[:]...)
	out = append(out, payload...)
	if len(payload)&1 != 0 {
		out = append(out, 0)
	}
	return out
}

func buildTestWebP(chunks ...[]byte) []byte {
	body := []byte("WEBP")
	for _, chunk := range chunks {
		body = append(body, chunk...)
	}
	out := []byte("RIFF")
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(body)))
	out = append(out, size[:]...)
	out = append(out, body...)
	return out
}

func testVP8XPayload(width, height int, anim bool) []byte {
	payload := make([]byte, 10)
	if anim {
		payload[0] |= 0x02
	}
	put24(payload[4:7], uint32(width-1))
	put24(payload[7:10], uint32(height-1))
	return payload
}

func testVP8Payload(width, height int) []byte {
	payload := make([]byte, 10)
	payload[0] = 0x10 // key frame
	payload[3], payload[4], payload[5] = 0x9d, 0x01, 0x2a
	binary.LittleEndian.PutUint16(payload[6:8], uint16(width)&0x3fff)
	binary.LittleEndian.PutUint16(payload[8:10], uint16(height)&0x3fff)
	return payload
}

func testANMFPayload(x, y, width, height int, imageChunk []byte) []byte {
	payload := make([]byte, 16)
	put24(payload[0:3], uint32(x/2))
	put24(payload[3:6], uint32(y/2))
	put24(payload[6:9], uint32(width-1))
	put24(payload[9:12], uint32(height-1))
	put24(payload[12:15], 10) // duration
	payload = append(payload, imageChunk...)
	return payload
}

// buildAnimatedWebP builds a structurally valid ANIM/ANMF WebP. Each frame
// carries a VP8L sub-chunk; validateWebPOutput does not decode frame pixels.
func buildAnimatedWebP(width, height int, frames [][4]int) []byte {
	chunks := [][]byte{
		testChunk("VP8X", testVP8XPayload(width, height, true)),
		testChunk("ANIM", []byte{0, 0, 0, 0, 0, 0}),
	}
	for _, rect := range frames {
		anmf := testANMFPayload(rect[0], rect[1], rect[2], rect[3], testChunk("VP8L", []byte{0x2f, 0, 0, 0, 0}))
		chunks = append(chunks, testChunk("ANMF", anmf))
	}
	return buildTestWebP(chunks...)
}

func TestValidateWebPOutput(t *testing.T) {
	const width, height = 320, 180
	valid := buildAnimatedWebP(width, height, [][4]int{{0, 0, width, height}, {0, 0, width, height}})
	if err := validateWebPOutput(valid, width, height, false, 2); err != nil {
		t.Fatalf("valid animated WebP rejected: %v", err)
	}
	if err := validateWebPOutput(valid, width, height, true, 2); err != nil {
		t.Fatalf("valid animated WebP rejected for identical input: %v", err)
	}
	if err := validateWebPOutput(valid, width+1, height, false, 2); err == nil || !strings.Contains(err.Error(), "尺寸") {
		t.Fatalf("wrong dimensions error = %v", err)
	}
	if err := validateWebPOutput(valid, width, height, false, 1); err == nil || !strings.Contains(err.Error(), "帧数") {
		t.Fatalf("too many frames error = %v", err)
	}

	// Missing ANIM (VP8X animation flag + ANMF only).
	noANIM := buildTestWebP(
		testChunk("VP8X", testVP8XPayload(width, height, true)),
		testChunk("ANMF", testANMFPayload(0, 0, width, height, testChunk("VP8L", []byte{0x2f, 0, 0, 0, 0}))),
	)
	if err := validateWebPOutput(noANIM, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "ANIM") {
		t.Fatalf("missing ANIM error = %v", err)
	}

	// ANIM but no ANMF.
	noANMF := buildTestWebP(
		testChunk("VP8X", testVP8XPayload(width, height, true)),
		testChunk("ANIM", []byte{0, 0, 0, 0, 0, 0}),
	)
	if err := validateWebPOutput(noANMF, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "ANMF") {
		t.Fatalf("missing ANMF error = %v", err)
	}

	// ANIM/ANMF but no VP8X.
	noVP8X := buildTestWebP(
		testChunk("ANIM", []byte{0, 0, 0, 0, 0, 0}),
		testChunk("ANMF", testANMFPayload(0, 0, width, height, testChunk("VP8L", []byte{0x2f, 0, 0, 0, 0}))),
		testChunk("ANMF", testANMFPayload(0, 0, width, height, testChunk("VP8L", []byte{0x2f, 0, 0, 0, 0}))),
	)
	if err := validateWebPOutput(noVP8X, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "VP8X") {
		t.Fatalf("missing VP8X error = %v", err)
	}

	// A single ANMF is not a complete animation for non-identical input, but
	// is accepted when every input frame was identical.
	oneFrame := buildAnimatedWebP(width, height, [][4]int{{0, 0, width, height}})
	if err := validateWebPOutput(oneFrame, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "不是完整动图") {
		t.Fatalf("single ANMF non-identical error = %v", err)
	}
	if err := validateWebPOutput(oneFrame, width, height, true, 2); err != nil {
		t.Fatalf("single ANMF identical should be accepted: %v", err)
	}

	// Frame rectangle outside the canvas.
	outOfBounds := buildAnimatedWebP(width, height, [][4]int{{width, 0, width, height}, {0, 0, width, height}})
	if err := validateWebPOutput(outOfBounds, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "超出画布") {
		t.Fatalf("out-of-bounds ANMF error = %v", err)
	}

	// ANMF with an unsupported sub-chunk.
	badSub := buildTestWebP(
		testChunk("VP8X", testVP8XPayload(width, height, true)),
		testChunk("ANIM", []byte{0, 0, 0, 0, 0, 0}),
		testChunk("ANMF", testANMFPayload(0, 0, width, height, testChunk("JUNK", []byte{1, 2, 3, 4}))),
		testChunk("ANMF", testANMFPayload(0, 0, width, height, testChunk("JUNK", []byte{1, 2, 3, 4}))),
	)
	if err := validateWebPOutput(badSub, width, height, false, 2); err == nil {
		t.Fatalf("ANMF with JUNK sub-chunk should fail")
	}

	// Still WebP: accepted for identical input, rejected for non-identical.
	still := buildTestWebP(testChunk("VP8 ", testVP8Payload(width, height)))
	if err := validateWebPOutput(still, width, height, true, 2); err != nil {
		t.Fatalf("still WebP for identical input should be accepted: %v", err)
	}
	if err := validateWebPOutput(still, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "不是完整动图") {
		t.Fatalf("still WebP non-identical error = %v", err)
	}
	if err := validateWebPOutput(still, width+1, height, true, 2); err == nil || !strings.Contains(err.Error(), "尺寸") {
		t.Fatalf("still WebP wrong dimensions error = %v", err)
	}

	// Truncated container and non-WebP input.
	if err := validateWebPOutput(valid[:len(valid)-4], width, height, false, 2); err == nil {
		t.Fatalf("truncated WebP should fail")
	}
	if err := validateWebPOutput([]byte("not a webp"), width, height, false, 2); err == nil {
		t.Fatalf("non-WebP should fail")
	}
}

// --------------------------------------------------------------------------
// APNG test fixtures
// --------------------------------------------------------------------------

func testPNGChunk(chunkType string, payload []byte) []byte {
	out := make([]byte, 0, 12+len(payload))
	var word [4]byte
	binary.BigEndian.PutUint32(word[:], uint32(len(payload)))
	out = append(out, word[:]...)
	out = append(out, chunkType...)
	out = append(out, payload...)
	crc := crc32.ChecksumIEEE(append([]byte(chunkType), payload...))
	binary.BigEndian.PutUint32(word[:], crc)
	out = append(out, word[:]...)
	return out
}

func testPNGBase(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 10, G: 20, B: 30, A: 0xff}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG fixture: %v", err)
	}
	return buf.Bytes()
}

func testACTLPayload(frames uint32) []byte {
	payload := make([]byte, 8)
	binary.BigEndian.PutUint32(payload[0:4], frames)
	binary.BigEndian.PutUint32(payload[4:8], 0) // plays
	return payload
}

func testFCTLPayload(seq uint32, x, y, width, height int) []byte {
	payload := make([]byte, 26)
	binary.BigEndian.PutUint32(payload[0:4], seq)
	binary.BigEndian.PutUint32(payload[4:8], uint32(width))
	binary.BigEndian.PutUint32(payload[8:12], uint32(height))
	binary.BigEndian.PutUint32(payload[12:16], uint32(x))
	binary.BigEndian.PutUint32(payload[16:20], uint32(y))
	binary.BigEndian.PutUint16(payload[20:22], 1)  // delay num
	binary.BigEndian.PutUint16(payload[22:24], 10) // delay den
	payload[24] = 0                                // dispose
	payload[25] = 0                                // blend
	return payload
}

// buildAPNGTest inserts acTL (when acTLFrames > 0) and fcTL chunks into a valid
// PNG default image. The PNG data itself is unchanged, so image/png decodes it;
// the APNG chunks carry the animation structure the validator reads.
func buildAPNGTest(t *testing.T, width, height int, acTLFrames int, rects [][4]int) []byte {
	t.Helper()
	base := testPNGBase(t, width, height)
	const ihdrEnd = 8 + 25
	if len(base) < ihdrEnd+12 || string(base[12:16]) != "IHDR" {
		t.Fatalf("unexpected PNG fixture layout")
	}
	iendStart := len(base) - 12
	if string(base[iendStart+4:iendStart+8]) != "IEND" {
		t.Fatalf("unexpected IEND position")
	}
	var inserted []byte
	if acTLFrames > 0 {
		inserted = append(inserted, testPNGChunk("acTL", testACTLPayload(uint32(acTLFrames)))...)
	}
	for i, rect := range rects {
		inserted = append(inserted, testPNGChunk("fcTL", testFCTLPayload(uint32(i), rect[0], rect[1], rect[2], rect[3]))...)
	}
	out := make([]byte, 0, len(base)+len(inserted))
	out = append(out, base[:ihdrEnd]...)
	out = append(out, inserted...)
	out = append(out, base[ihdrEnd:iendStart]...)
	out = append(out, base[iendStart:]...)
	return out
}

func TestValidateAPNGOutput(t *testing.T) {
	const width, height = 320, 180
	valid := buildAPNGTest(t, width, height, 2, [][4]int{{0, 0, width, height}, {0, 0, width, height}})
	if err := validateAPNGOutput(valid, width, height, false, 2); err != nil {
		t.Fatalf("valid APNG rejected: %v", err)
	}
	if err := validateAPNGOutput(valid, width+1, height, false, 2); err == nil || !strings.Contains(err.Error(), "尺寸") {
		t.Fatalf("wrong dimensions error = %v", err)
	}
	if err := validateAPNGOutput(valid, width, height, false, 1); err == nil || !strings.Contains(err.Error(), "帧数") {
		t.Fatalf("too many frames error = %v", err)
	}

	// Static PNG (no acTL): allowed only for all-identical input.
	static := buildAPNGTest(t, width, height, 0, nil)
	if err := validateAPNGOutput(static, width, height, true, 2); err != nil {
		t.Fatalf("static PNG for identical input should be accepted: %v", err)
	}
	if err := validateAPNGOutput(static, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "acTL") {
		t.Fatalf("static PNG non-identical error = %v", err)
	}

	// acTL but only one fcTL: not a complete animation for non-identical input.
	oneFrame := buildAPNGTest(t, width, height, 1, [][4]int{{0, 0, width, height}})
	if err := validateAPNGOutput(oneFrame, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "不是完整动图") {
		t.Fatalf("one fcTL non-identical error = %v", err)
	}
	if err := validateAPNGOutput(oneFrame, width, height, true, 2); err != nil {
		t.Fatalf("one-frame APNG for identical input should be accepted: %v", err)
	}

	// acTL claims frames but no fcTL at all.
	noFCTL := buildAPNGTest(t, width, height, 2, nil)
	if err := validateAPNGOutput(noFCTL, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "fcTL") {
		t.Fatalf("missing fcTL error = %v", err)
	}

	// Frame rectangle outside the canvas.
	outOfBounds := buildAPNGTest(t, width, height, 2, [][4]int{{width, 0, width, height}, {0, 0, width, height}})
	if err := validateAPNGOutput(outOfBounds, width, height, false, 2); err == nil || !strings.Contains(err.Error(), "超出画布") {
		t.Fatalf("out-of-bounds fcTL error = %v", err)
	}

	// Not a PNG / truncated PNG.
	if err := validateAPNGOutput([]byte("not a png"), width, height, false, 2); err == nil {
		t.Fatalf("non-PNG should fail")
	}
	if err := validateAPNGOutput(valid[:len(valid)-12], width, height, false, 2); err == nil {
		t.Fatalf("truncated APNG should fail")
	}
}
