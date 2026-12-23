package tray

import (
	"bytes"
	"encoding/binary"
)

// generateSpeakerICO builds a minimal 16x16 32-bit RGBA Windows .ico in memory
// so the single binary needs no external icon file.
func generateSpeakerICO() []byte {
	const w, h = 16, 16
	const dibHeaderSize = 40
	const xorBytes = w * h * 4
	const andRowBytes = ((w + 31) / 32) * 4
	const andBytes = andRowBytes * h
	const imageSize = dibHeaderSize + xorBytes + andBytes

	var buf bytes.Buffer
	// ICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // reserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // type = ICO
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // count = 1

	// ICONDIRENTRY
	buf.WriteByte(byte(w))
	buf.WriteByte(byte(h))
	buf.WriteByte(0) // palette
	buf.WriteByte(0) // reserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))         // planes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))        // bit count
	_ = binary.Write(&buf, binary.LittleEndian, uint32(imageSize)) // bytes in res
	_ = binary.Write(&buf, binary.LittleEndian, uint32(6+16))      // offset

	// BITMAPINFOHEADER
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dibHeaderSize))
	_ = binary.Write(&buf, binary.LittleEndian, int32(w))
	_ = binary.Write(&buf, binary.LittleEndian, int32(h*2)) // height * 2 for XOR + AND
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(xorBytes+andBytes))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))

	// Draw a sky-blue rounded circle with a white speaker glyph (bottom-up BGRA).
	pixels := make([]byte, xorBytes)
	setPx := func(x, y int, r, g, b, a byte) {
		if x < 0 || x >= w || y < 0 || y >= h {
			return
		}
		// ICO DIB is bottom-up
		row := (h - 1 - y) * w * 4
		idx := row + x*4
		pixels[idx+0] = b
		pixels[idx+1] = g
		pixels[idx+2] = r
		pixels[idx+3] = a
	}

	// Background badge circle
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx := float64(x) - 7.5
			dy := float64(y) - 7.5
			if dx*dx+dy*dy <= 7.2*7.2 {
				setPx(x, y, 0x0e, 0xa5, 0xe9, 0xff)
			}
		}
	}

	// Speaker body (white)
	for y := 6; y <= 9; y++ {
		for x := 3; x <= 5; x++ {
			setPx(x, y, 0xff, 0xff, 0xff, 0xff)
		}
	}
	// Speaker cone
	for y := 5; y <= 10; y++ {
		setPx(6, y, 0xff, 0xff, 0xff, 0xff)
	}
	for y := 4; y <= 11; y++ {
		setPx(7, y, 0xff, 0xff, 0xff, 0xff)
		setPx(8, y, 0xff, 0xff, 0xff, 0xff)
	}
	// Sound waves
	for _, pt := range [][2]int{{10, 6}, {10, 7}, {10, 8}, {10, 9}, {12, 5}, {12, 6}, {12, 9}, {12, 10}} {
		setPx(pt[0], pt[1], 0xff, 0xff, 0xff, 0xff)
	}

	buf.Write(pixels)
	// AND mask (all 0 since alpha channel handles transparency)
	buf.Write(make([]byte, andBytes))
	return buf.Bytes()
}
