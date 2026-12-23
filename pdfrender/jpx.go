package pdfrender

import (
	"errors"

	"browser/pdfread/jpx"
)

// decodeJPX decodes JPEG 2000 data (pdfread/jpx) into interleaved 8-bit
// samples. alpha holds an opacity channel (SMaskInData) or nil; the
// colour samples then exclude it.
func decodeJPX(data []byte, maxPixels int64, reduce int) (w, h int, samples []byte, comps int, alpha []byte, err error) {
	img, err := jpx.Decode(data, jpx.Options{MaxPixels: maxPixels, Reduce: reduce})
	if err != nil && img == nil {
		return 0, 0, nil, 0, nil, err
	}
	if img == nil || img.Width <= 0 || img.Height <= 0 || img.NumComps <= 0 || len(img.Data) < img.Width*img.Height*img.NumComps {
		return 0, 0, nil, 0, nil, errors.New("pdf: bad JPX image")
	}
	w, h, comps = img.Width, img.Height, img.NumComps
	samples = img.Data
	if a := img.AlphaComp; a >= 0 && a < comps && comps > 1 {
		n := w * h
		alpha = make([]byte, n)
		out := make([]byte, n*(comps-1))
		for i, o := 0, 0; i < n; i++ {
			px := samples[i*comps : i*comps+comps]
			alpha[i] = px[a]
			for c := 0; c < comps; c++ {
				if c != a {
					out[o] = px[c]
					o++
				}
			}
		}
		samples, comps = out, comps-1
	}
	return w, h, samples, comps, alpha, nil
}
