package clienttools

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"

	"golang.org/x/image/draw"
)

const (
	// MaxLocalImageLongestSide caps the longest edge of local multimodal images (<= 1600px).
	MaxLocalImageLongestSide = 1600
	// MaxLocalImageBytes caps locally encoded multimodal JPEGs to <= 320 KiB
	// (comfortably within the server's 512 KiB tool-result image hard guard).
	MaxLocalImageBytes = 320 * 1024
)

// ReadJPEGExifOrientation parses JPEG APP1 EXIF IFD0 tag 0x0112 (Orientation) purely in Go.
// Returns 1..8 when found and valid, or 1 on non-JPEG / missing / malformed EXIF.
func ReadJPEGExifOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	i := 2
	for i < len(data) {
		// Skip fill bytes before marker.
		for i < len(data) && data[i] != 0xFF {
			i++
		}
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			break
		}
		marker := data[i]
		i++
		// SOS (Start of Scan) or EOI: metadata segments are finished.
		if marker == 0xDA || marker == 0xD9 {
			break
		}
		// Standalone markers without payload length.
		if (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			continue
		}
		if i+2 > len(data) {
			break
		}
		segLen := int(binary.BigEndian.Uint16(data[i : i+2]))
		if segLen < 2 || i+segLen > len(data) {
			break
		}
		payload := data[i+2 : i+segLen]
		i += segLen

		if marker != 0xE1 {
			continue
		}
		if len(payload) < 14 || !bytes.Equal(payload[:6], []byte("Exif\x00\x00")) {
			continue
		}
		if orient := parseTIFFOrientation(payload[6:]); orient >= 1 && orient <= 8 {
			return orient
		}
	}
	return 1
}

func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifdOffset := int(bo.Uint32(tiff[4:8]))
	if ifdOffset < 8 || ifdOffset+2 > len(tiff) {
		return 1
	}
	numEntries := int(bo.Uint16(tiff[ifdOffset : ifdOffset+2]))
	entryStart := ifdOffset + 2
	for e := 0; e < numEntries; e++ {
		off := entryStart + e*12
		if off+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[off : off+2])
		if tag != 0x0112 {
			continue
		}
		typ := bo.Uint16(tiff[off+2 : off+4])
		cnt := bo.Uint32(tiff[off+4 : off+8])
		if typ != 3 || cnt < 1 {
			return 1
		}
		val := int(bo.Uint16(tiff[off+8 : off+10]))
		if val >= 1 && val <= 8 {
			return val
		}
		return 1
	}
	return 1
}

// ApplyExifOrientation transforms img pixels into upright visual orientation for EXIF values 1..8.
func ApplyExifOrientation(img image.Image, orient int) image.Image {
	if img == nil || orient <= 1 || orient > 8 {
		return img
	}
	sb := img.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return img
	}

	var dw, dh int
	switch orient {
	case 2, 3, 4:
		dw, dh = sw, sh
	case 5, 6, 7, 8:
		dw, dh = sh, sw
	default:
		return img
	}

	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			c := img.At(sb.Min.X+x, sb.Min.Y+y)
			var dx, dy int
			switch orient {
			case 2: // flip horizontal
				dx, dy = sw-1-x, y
			case 3: // rotate 180
				dx, dy = sw-1-x, sh-1-y
			case 4: // flip vertical
				dx, dy = x, sh-1-y
			case 5: // transpose
				dx, dy = y, x
			case 6: // rotate 90 CW
				dx, dy = sh-1-y, x
			case 7: // transverse
				dx, dy = sh-1-y, sw-1-x
			case 8: // rotate 270 CW (90 CCW)
				dx, dy = y, sw-1-x
			}
			dst.Set(dx, dy, c)
		}
	}
	return dst
}

// DecodeImageUpright validates pixel-bomb dimensions via image.DecodeConfig before decoding
// an image and applying EXIF orientation correction for JPEGs.
func DecodeImageUpright(data []byte) (image.Image, string, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", ctWrapErr("ct.doc.img_meta_fail", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, "", errors.New(ctT("ct.doc.img_invalid_size"))
	}
	if cfg.Width > localImageMaxDim || cfg.Height > localImageMaxDim || int64(cfg.Width)*int64(cfg.Height) > localImageMaxPixels {
		return nil, "", errors.New(ctTf("ct.doc.img_too_large", cfg.Width, cfg.Height))
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", err
	}
	if format == "jpeg" || (len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF) {
		if orient := ReadJPEGExifOrientation(data); orient >= 2 && orient <= 8 {
			img = ApplyExifOrientation(img, orient)
		}
	}
	return img, format, nil
}

// EncodeLocalImageJPEG scales img proportionally so its longest edge <= maxLongestSide
// (default 1600px), flattens alpha onto white, and encodes JPEG strictly <= maxBytes
// (default 320 KiB) by stepping quality and then dimensions.
func EncodeLocalImageJPEG(img image.Image, maxLongestSide, maxBytes int) ([]byte, error) {
	if img == nil {
		return nil, errors.New("nil image")
	}
	if maxLongestSide <= 0 {
		maxLongestSide = MaxLocalImageLongestSide
	}
	if maxBytes <= 0 {
		maxBytes = MaxLocalImageBytes
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, errors.New("empty image dimensions")
	}

	scaleLongest := func(src image.Image, limit int) *image.RGBA {
		sb := src.Bounds()
		sw, sh := sb.Dx(), sb.Dy()
		dstW, dstH := sw, sh
		longest := sw
		if sh > longest {
			longest = sh
		}
		if limit > 0 && longest > limit {
			scale := float64(limit) / float64(longest)
			dstW = int(math.Round(float64(sw) * scale))
			dstH = int(math.Round(float64(sh) * scale))
			if dstW < 1 {
				dstW = 1
			}
			if dstH < 1 {
				dstH = 1
			}
		}
		dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
		if dstW == sw && dstH == sh {
			draw.Draw(dst, dst.Bounds(), src, sb.Min, draw.Over)
		} else {
			draw.CatmullRom.Scale(dst, dst.Bounds(), src, sb, draw.Over, nil)
		}
		return dst
	}

	encodeAt := func(src image.Image, q int) ([]byte, error) {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: q}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		return buf.Bytes(), nil
	}

	cur := scaleLongest(img, maxLongestSide)
	var data []byte
	var err error
	for _, q := range []int{82, 70, 55, 42, 30} {
		data, err = encodeAt(cur, q)
		if err != nil {
			return nil, err
		}
		if len(data) <= maxBytes {
			return data, nil
		}
	}

	for step := 0; step < 6 && len(data) > maxBytes; step++ {
		cb := cur.Bounds()
		longest := cb.Dx()
		if cb.Dy() > longest {
			longest = cb.Dy()
		}
		nextLimit := int(math.Round(float64(longest) * 0.75))
		if nextLimit < 64 {
			break
		}
		cur = scaleLongest(cur, nextLimit)
		for _, q := range []int{55, 40, 30} {
			data, err = encodeAt(cur, q)
			if err != nil {
				return nil, err
			}
			if len(data) <= maxBytes {
				return data, nil
			}
		}
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("encoded image exceeds maximum allowed size (%d bytes)", maxBytes)
	}
	return data, nil
}
