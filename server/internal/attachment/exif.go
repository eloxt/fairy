package attachment

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"

	"github.com/eloxt/fairy/shared/protocol"
)

var (
	// ErrUnsupportedImageFormat is returned when raw bytes do not match PNG/JPEG/WebP/GIF magic or container structure.
	ErrUnsupportedImageFormat = errors.New("unsupported or corrupted image format")
	// ErrImageDimensionsExceeded is returned when image dimensions exceed 8192x8192 or 32M pixels.
	ErrImageDimensionsExceeded = errors.New("image dimensions exceed allowed limit")
	// ErrImageDecodeFailed is returned when decoding the image bitstream fails.
	ErrImageDecodeFailed = errors.New("image decode failed")
)

const (
	maxEXIFJPEGSegments = 128
	maxEXIFIFDEntries   = 256
)

// ReadJPEGEXIFOrientation parses the JPEG APP1 Exif TIFF IFD0 Orientation tag (0x0112)
// in pure Go without CGO or third-party EXIF libraries.
// It returns an orientation in 1..8, defaulting to 1 when absent, non-JPEG, or malformed.
func ReadJPEGEXIFOrientation(raw []byte) int {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 1
	}

	pos := 2
	for segCount := 0; segCount < maxEXIFJPEGSegments && pos+2 <= len(raw); segCount++ {
		if raw[pos] != 0xFF {
			return 1
		}
		for pos < len(raw) && raw[pos] == 0xFF {
			pos++
		}
		if pos >= len(raw) {
			return 1
		}
		marker := raw[pos]
		pos++

		// SOS (0xDA) starts entropy-coded scan data; EOI (0xD9) ends the JPEG.
		if marker == 0xDA || marker == 0xD9 {
			return 1
		}
		// Standalone markers without payload length: stuffed 0x00, TEM (0x01), RST0..RST7 (0xD0..0xD7), SOI (0xD8).
		if marker == 0x00 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8) {
			continue
		}

		if pos+2 > len(raw) {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(raw[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(raw) {
			return 1
		}
		payload := raw[pos+2 : pos+segLen]
		pos += segLen

		if marker == 0xE1 && len(payload) >= 6 && bytes.Equal(payload[:6], []byte("Exif\x00\x00")) {
			if orient := parseTIFFOrientation(payload[6:]); orient >= 1 && orient <= 8 {
				return orient
			}
		}
	}
	return 1
}

func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 0
	}
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(tiff[2:4]) != 0x002A {
		return 0
	}
	ifdOff := uint64(bo.Uint32(tiff[4:8]))
	if ifdOff < 8 || ifdOff+2 > uint64(len(tiff)) {
		return 0
	}
	entryCount := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	if entryCount > maxEXIFIFDEntries {
		entryCount = maxEXIFIFDEntries
	}
	for i := 0; i < entryCount; i++ {
		entryOff := ifdOff + 2 + uint64(i)*12
		if entryOff+12 > uint64(len(tiff)) {
			break
		}
		tag := bo.Uint16(tiff[entryOff : entryOff+2])
		if tag != 0x0112 {
			continue
		}
		typ := bo.Uint16(tiff[entryOff+2 : entryOff+4])
		count := bo.Uint32(tiff[entryOff+4 : entryOff+8])
		if count < 1 {
			return 0
		}
		var val int
		switch typ {
		case 3: // SHORT (2 bytes stored at start of the 4-byte value/offset field)
			val = int(bo.Uint16(tiff[entryOff+8 : entryOff+10]))
		case 4: // LONG
			val = int(bo.Uint32(tiff[entryOff+8 : entryOff+12]))
		default:
			return 0
		}
		if val >= 1 && val <= 8 {
			return val
		}
		return 0
	}
	return 0
}

// ApplyOrientation transforms img according to EXIF Orientation (1..8) into an upright NRGBA image.
// For orientation 1 or out-of-range values, img is returned unmodified.
func ApplyOrientation(img image.Image, orientation int) image.Image {
	if img == nil || orientation <= 1 || orientation > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return img
	}

	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(src, src.Rect, img, b.Min, draw.Src)

	dw, dh := w, h
	if orientation >= 5 {
		dw, dh = h, w
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))

	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			sx, sy := x, y
			switch orientation {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			srcOff := sy*src.Stride + sx*4
			dstOff := y*dst.Stride + x*4
			copy(dst.Pix[dstOff:dstOff+4], src.Pix[srcOff:srcOff+4])
		}
	}
	return dst
}

// DecodeUprightImage is the single image decode entry point across upload parsing, thumbnails,
// and LLM image preparation. It validates real magic bytes, enforces <=8192x8192 & <=32Mpx
// dimensions before allocating pixel buffers, decodes the image (first frame for GIF),
// and applies JPEG EXIF orientation 2..8 when present.
func DecodeUprightImage(raw []byte) (img image.Image, format string, oriented bool, err error) {
	mimeType, ok := detectImageMagic(raw)
	if !ok {
		return nil, "", false, ErrUnsupportedImageFormat
	}

	var w, h int
	switch mimeType {
	case "image/png":
		w, h, ok = parsePNGDimensions(raw)
		format = "png"
	case "image/jpeg":
		w, h, ok = parseJPEGDimensions(raw)
		format = "jpeg"
	case "image/webp":
		w, h, ok = parseWebPDimensions(raw)
		format = "webp"
	case "image/gif":
		w, h, ok = parseGIFDimensions(raw)
		format = "gif"
	default:
		return nil, "", false, ErrUnsupportedImageFormat
	}
	if !ok {
		return nil, "", false, ErrUnsupportedImageFormat
	}
	if !protocol.IsWithinAttachmentImageDimensions(w, h) {
		return nil, "", false, ErrImageDimensionsExceeded
	}

	decoded, decErr := decodeImageFrame(raw, mimeType)
	if decErr != nil {
		return nil, "", false, ErrImageDecodeFailed
	}
	bounds := decoded.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 || !protocol.IsWithinAttachmentImageDimensions(bounds.Dx(), bounds.Dy()) {
		return nil, "", false, ErrImageDimensionsExceeded
	}

	if format == "jpeg" {
		if o := ReadJPEGEXIFOrientation(raw); o >= 2 && o <= 8 {
			decoded = ApplyOrientation(decoded, o)
			oriented = true
		}
	}
	return decoded, format, oriented, nil
}
