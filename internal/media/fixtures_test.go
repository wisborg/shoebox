package media

import "encoding/binary"

// twelveBitJPEG is a grey JPEG of twelve bits a sample (extended
// sequential, SOF1), which Go's decoder does not take, written here: each
// 8 by 8 block flat, of the 12-bit value value(bx, by), coded by its DC
// coefficient alone. w and h are multiples of 8.
func twelveBitJPEG(w, h int, value func(bx, by int) int) []byte {
	return greyJPEG(12, w, h, value, false, false)
}

// greyJPEG is a grey JPEG of the given precision, 8 or 12 bits, as
// twelveBitJPEG; past16, its first block's DC difference is coded in
// category 17, past what the format allows: Go reads its header, and
// refuses it only as it decodes. progressive, it is a progressive JPEG
// (SOF2) of its first scan alone, of the DC coefficients: whole, as each
// block is flat, but for what a scan of its AC coefficients would add.
func greyJPEG(precision, w, h int, value func(bx, by int) int, past16, progressive bool) []byte {
	seg := func(marker byte, data []byte) []byte {
		b := []byte{0xff, marker, byte((len(data) + 2) >> 8), byte(len(data) + 2)}
		return append(b, data...)
	}
	out := []byte{0xff, 0xd8}
	// A quantisation table of ones: each coefficient as it is.
	dqt := []byte{0x00}
	for range 64 {
		dqt = append(dqt, 1)
	}
	out = append(out, seg(0xdb, dqt)...)
	sof := []byte{byte(precision), byte(h >> 8), byte(h), byte(w >> 8), byte(w), 1, 1, 0x11, 0}
	marker := 0xc0 + byte(precision/12) // SOF0 for 8 bits, SOF1 for 12
	if progressive {
		marker = 0xc2
	}
	out = append(out, seg(marker, sof)...)
	// DC: sixteen categories, 0 to 15 -- eighteen, to 17, if past16 --
	// each a code of five bits, its own number. AC: the end of the block
	// alone, the code 0.
	categories := 16
	if past16 {
		categories = 18
	}
	dc := []byte{0x00, 0, 0, 0, 0, byte(categories), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	for v := range categories {
		dc = append(dc, byte(v))
	}
	ac := []byte{0x10, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x00}
	out = append(out, seg(0xc4, dc)...)
	out = append(out, seg(0xc4, ac)...)
	if progressive {
		out = append(out, seg(0xda, []byte{1, 1, 0x00, 0, 0, 0})...) // DC alone
	} else {
		out = append(out, seg(0xda, []byte{1, 1, 0x00, 0, 63, 0})...)
	}

	var acc uint32
	var n uint
	put := func(v uint32, bits uint) {
		for i := bits; i > 0; i-- {
			acc = acc<<1 | (v>>(i-1))&1
			if n++; n == 8 {
				out = append(out, byte(acc))
				if byte(acc) == 0xff {
					out = append(out, 0) // stuffed, as the format has it
				}
				acc, n = 0, 0
			}
		}
	}
	prev := 0
	for by := range h / 8 {
		for bx := range w / 8 {
			// A flat block's DC coefficient is eight times its level, less
			// the middle of its range (2048 of 12 bits).
			coef := 8 * (value(bx, by) - 1<<(precision-1))
			diff := coef - prev
			prev = coef
			if past16 && bx == 0 && by == 0 {
				put(17, 5)
				put(1<<16, 17)
				put(0, 1)
				continue
			}
			mag := max(diff, -diff)
			s := uint(0)
			for mag>>s != 0 {
				s++
			}
			put(uint32(s), 5)
			if diff < 0 {
				diff += 1<<s - 1
			}
			put(uint32(diff), s)
			if !progressive {
				put(0, 1) // the end of the block
			}
		}
	}
	for n != 0 {
		put(1, 1)
	}
	return binary.BigEndian.AppendUint16(out, 0xffd9)
}
