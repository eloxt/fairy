package attachment

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"

	"golang.org/x/image/draw"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	llmSliceAspectThreshold = 2.5
	llmSliceVerticalMinLong = 2048
	llmSliceHorizMinLong    = 4000
	llmSliceShortMax        = 1024
	llmSliceLong            = 1536
	llmSliceOverlap         = 64
	llmSliceStride          = llmSliceLong - llmSliceOverlap // 1472
	llmSliceMaxCount        = 8
	llmSliceMaxTotalLong    = llmSliceLong + llmSliceStride*(llmSliceMaxCount-1) // 11840

	llmMultiSliceAggregateBudgetBytes = 18_000_000

	llmDownscaleMinLongEdge = 512
	llmDownscaleMaxRounds   = 4
)

// PreparedLLMImage represents a single upright, size-bounded image slice ready for LLM vision input.
type PreparedLLMImage struct {
	Data     []byte
	MIMEType string
	Width    int
	Height   int
	SliceIdx int
	Total    int
}

type imageSlicePlan struct {
	srcRect image.Rectangle
	dstW    int
	dstH    int
}

// PrepareImageForLLM is the V2.1-compatible single-image wrapper around PrepareImagesForLLM.
// Callers needing multi-slice long-image support should use PrepareImagesForLLM directly.
func PrepareImageForLLM(raw []byte, mimeType string) ([]byte, string, error) {
	slices, err := PrepareImagesForLLM(raw, mimeType)
	if err != nil {
		return nil, "", err
	}
	if len(slices) == 0 {
		return nil, "", errors.New("no prepared image slices produced")
	}
	return slices[0].Data, slices[0].MIMEType, nil
}

// PrepareImagesForLLM decodes raw bytes through DecodeUprightImage (EXIF 2-8 + dimension guards),
// slices ultra-long images in memory (up to 8 slices with 64px overlap while avoiding Retina 2880x1800 false slices),
// enforces MaxAttachmentLLMImageBytes (3,700,000 B so Base64 stays strictly < 5 MB),
// and sets MIMEType exclusively from real magic-byte sniffing of the final encoded output.
func PrepareImagesForLLM(raw []byte, declaredMIME string) ([]PreparedLLMImage, error) {
	return PrepareImagesForLLMWithMaxSlices(raw, declaredMIME, llmSliceMaxCount)
}

// PrepareImagesForLLMWithMaxSlices behaves like PrepareImagesForLLM while bounding the slice count
// to maxSlices (clamped to [1, llmSliceMaxCount]) so multi-image messages proportionally scale
// long images across 100% of their span within remaining slice quota instead of dropping tail slices.
func PrepareImagesForLLMWithMaxSlices(raw []byte, declaredMIME string, maxSlices int) ([]PreparedLLMImage, error) {
	_ = declaredMIME // Never trust client- or DB-declared MIME; always sniff real magic bytes.
	if len(raw) == 0 {
		return nil, errors.New("empty image data")
	}
	if maxSlices <= 0 || maxSlices > llmSliceMaxCount {
		maxSlices = llmSliceMaxCount
	}

	img, format, oriented, err := DecodeUprightImage(raw)
	if err != nil {
		return nil, err
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	shouldSlice := shouldSliceLLMImage(w, h)

	// Fast-path for already-upright, non-sliced, static PNG/JPEG images within edge and byte budgets.
	if !shouldSlice && !oriented && (format == "png" || format == "jpeg") &&
		w <= protocol.MaxAttachmentLLMImageEdge && h <= protocol.MaxAttachmentLLMImageEdge &&
		len(raw) <= protocol.MaxAttachmentLLMImageBytes {
		if realMIME, ok := sniffExactImageMIME(raw); ok && (realMIME == "image/png" || realMIME == "image/jpeg") {
			out := make([]byte, len(raw))
			copy(out, raw)
			return []PreparedLLMImage{{
				Data:     out,
				MIMEType: realMIME,
				Width:    w,
				Height:   h,
				SliceIdx: 0,
				Total:    1,
			}}, nil
		}
	}

	return prepareLLMImagesFromImageWithMax(img, format, maxSlices)
}

func shouldSliceLLMImage(w, h int) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	longSide, shortSide := max(w, h), min(w, h)
	isVertical := h >= w
	aspect := float64(longSide) / float64(max(shortSide, 1))
	return aspect > llmSliceAspectThreshold &&
		((isVertical && longSide > llmSliceVerticalMinLong) || (!isVertical && longSide > llmSliceHorizMinLong))
}

func planImageSlices(bounds image.Rectangle) []imageSlicePlan {
	return planImageSlicesWithMax(bounds, llmSliceMaxCount)
}

func planImageSlicesWithMax(bounds image.Rectangle, maxSlices int) []imageSlicePlan {
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	if maxSlices <= 0 || maxSlices > llmSliceMaxCount {
		maxSlices = llmSliceMaxCount
	}
	if !shouldSliceLLMImage(w, h) {
		dstW, dstH := fitMaxEdgeDims(w, h, protocol.MaxAttachmentLLMImageEdge)
		return []imageSlicePlan{{
			srcRect: bounds,
			dstW:    dstW,
			dstH:    dstH,
		}}
	}

	isVertical := h >= w
	longSide, shortSide := max(w, h), min(w, h)
	maxTotalLong := llmSliceLong + llmSliceStride*(maxSlices-1)

	scale := math.Min(1.0, float64(llmSliceShortMax)/float64(shortSide))
	if float64(longSide)*scale > float64(maxTotalLong) {
		scale = float64(maxTotalLong) / float64(longSide)
	}

	drawnLong := int(math.Round(float64(longSide) * scale))
	if drawnLong > maxTotalLong {
		drawnLong = maxTotalLong
	}
	if drawnLong < 1 {
		drawnLong = 1
	}
	drawnShort := max(1, int(math.Round(float64(shortSide)*scale)))

	if drawnLong <= llmSliceLong || maxSlices == 1 {
		dstW, dstH := drawnShort, drawnLong
		if !isVertical {
			dstW, dstH = drawnLong, drawnShort
		}
		return []imageSlicePlan{{
			srcRect: bounds,
			dstW:    dstW,
			dstH:    dstH,
		}}
	}

	plans := make([]imageSlicePlan, 0, maxSlices)
	for i := 0; i < maxSlices; i++ {
		dStart := i * llmSliceStride
		if dStart >= drawnLong {
			break
		}
		dEnd := dStart + llmSliceLong
		if dEnd > drawnLong {
			dEnd = drawnLong
		}
		dSpan := dEnd - dStart
		if dSpan <= 0 {
			break
		}

		srcStart := int(math.Floor(float64(dStart) / scale))
		srcEnd := int(math.Ceil(float64(dEnd) / scale))
		if dEnd == drawnLong || i == maxSlices-1 {
			srcEnd = longSide
		}
		if srcStart < 0 {
			srcStart = 0
		}
		if srcStart >= longSide {
			srcStart = longSide - 1
		}
		if srcEnd <= srcStart {
			srcEnd = srcStart + 1
		}
		if srcEnd > longSide {
			srcEnd = longSide
		}

		var rect image.Rectangle
		var dstW, dstH int
		if isVertical {
			rect = image.Rect(bounds.Min.X, bounds.Min.Y+srcStart, bounds.Max.X, bounds.Min.Y+srcEnd)
			dstW, dstH = drawnShort, dSpan
		} else {
			rect = image.Rect(bounds.Min.X+srcStart, bounds.Min.Y, bounds.Min.X+srcEnd, bounds.Max.Y)
			dstW, dstH = dSpan, drawnShort
		}
		plans = append(plans, imageSlicePlan{
			srcRect: rect,
			dstW:    max(1, dstW),
			dstH:    max(1, dstH),
		})
		if dEnd >= drawnLong {
			break
		}
	}
	return plans
}

func prepareLLMImagesFromImage(img image.Image, srcFormat string) ([]PreparedLLMImage, error) {
	return prepareLLMImagesFromImageWithMax(img, srcFormat, llmSliceMaxCount)
}

func prepareLLMImagesFromImageWithMax(img image.Image, srcFormat string, maxSlices int) ([]PreparedLLMImage, error) {
	plans := planImageSlicesWithMax(img.Bounds(), maxSlices)
	if len(plans) == 0 {
		return nil, errors.New("image has empty dimensions")
	}

	out := make([]PreparedLLMImage, 0, len(plans))
	total := len(plans)
	perSliceCap := protocol.MaxAttachmentLLMImageBytes
	if total > 1 {
		aggCap := llmMultiSliceAggregateBudgetBytes / total
		if aggCap < perSliceCap {
			perSliceCap = aggCap
		}
	}
	for idx, p := range plans {
		sliceImg := scaleCropNRGBA(img, p.srcRect, p.dstW, p.dstH)
		encoded, realMIME, outW, outH, err := encodeLLMImageUnderBudget(sliceImg, srcFormat, perSliceCap)
		if err != nil {
			return nil, err
		}
		out = append(out, PreparedLLMImage{
			Data:     encoded,
			MIMEType: realMIME,
			Width:    outW,
			Height:   outH,
			SliceIdx: idx,
			Total:    total,
		})
	}
	return out, nil
}

func fitMaxEdgeDims(w, h, maxEdge int) (int, int) {
	if w <= 0 || h <= 0 || maxEdge <= 0 || (w <= maxEdge && h <= maxEdge) {
		return w, h
	}
	if w >= h {
		return maxEdge, max(1, int(math.Round(float64(h)*float64(maxEdge)/float64(w))))
	}
	return max(1, int(math.Round(float64(w)*float64(maxEdge)/float64(h)))), maxEdge
}

func scaleCropNRGBA(src image.Image, srcRect image.Rectangle, dstW, dstH int) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, srcRect, draw.Src, nil)
	return dst
}

func imageHasTransparency(img *image.NRGBA) bool {
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0xFF {
			return true
		}
	}
	return false
}

func encodeLLMImageUnderBudget(img *image.NRGBA, srcFormat string, maxBytes int) ([]byte, string, int, int, error) {
	if img == nil || img.Bounds().Dx() <= 0 || img.Bounds().Dy() <= 0 {
		return nil, "", 0, 0, errors.New("empty image for LLM encoding")
	}
	if maxBytes <= 0 {
		maxBytes = protocol.MaxAttachmentLLMImageBytes
	}

	// Preserve PNG for transparent images (or small GIF/PNG inputs) when it already fits within budget.
	if (srcFormat == "png" || srcFormat == "gif" || srcFormat == "webp") && imageHasTransparency(img) {
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, img); err == nil && pngBuf.Len() <= maxBytes {
			out := pngBuf.Bytes()
			if realMIME, ok := sniffExactImageMIME(out); ok {
				return out, realMIME, img.Bounds().Dx(), img.Bounds().Dy(), nil
			}
		}
	}

	current := img
	for round := 0; round <= llmDownscaleMaxRounds; round++ {
		flat := flattenOnWhite(current)
		for _, quality := range []int{85, 75, 65, 50} {
			var jpgBuf bytes.Buffer
			if err := jpeg.Encode(&jpgBuf, flat, &jpeg.Options{Quality: quality}); err != nil {
				return nil, "", 0, 0, err
			}
			if jpgBuf.Len() <= maxBytes {
				out := jpgBuf.Bytes()
				realMIME, ok := sniffExactImageMIME(out)
				if !ok {
					return nil, "", 0, 0, errors.New("encoded image failed MIME verification")
				}
				return out, realMIME, flat.Bounds().Dx(), flat.Bounds().Dy(), nil
			}
		}

		// Scale both edges by 0.75x while protecting long edge >= 512px.
		cw, ch := current.Bounds().Dx(), current.Bounds().Dy()
		longSide := max(cw, ch)
		if round == llmDownscaleMaxRounds || longSide <= llmDownscaleMinLongEdge {
			break
		}
		targetLong := int(math.Round(float64(longSide) * 0.75))
		if targetLong < llmDownscaleMinLongEdge {
			targetLong = llmDownscaleMinLongEdge
		}
		if targetLong >= longSide {
			break
		}
		scale := float64(targetLong) / float64(longSide)
		nw := max(1, int(math.Round(float64(cw)*scale)))
		nh := max(1, int(math.Round(float64(ch)*scale)))
		current = scaleCropNRGBA(current, current.Bounds(), nw, nh)
	}

	return nil, "", 0, 0, errors.New("image exceeds LLM byte limit after progressive compression")
}

// sniffExactImageMIME verifies actual encoded image magic bytes (PNG/JPEG/WebP/GIF)
// so outgoing LLM requests never carry a mismatched or spoofed Content-Type.
func sniffExactImageMIME(data []byte) (string, bool) {
	return detectImageMagic(data)
}

// flattenNRGBAOnWhite is a small helper if ever needed; flattenOnWhite lives in parse.go.
var _ = color.White
