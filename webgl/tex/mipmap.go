package tex

// CanGenerateMipmap reports whether generateMipmap is allowed for the
// format (ES 3.0: colour-renderable and texture-filterable, not integer,
// not depth; WebGL 1: the unsized formats, L/A/LA included).
func CanGenerateMipmap(c Caps, f *Format) bool {
	if f == nil || !f.IsColor() || f.IsInteger() || !f.Filterable(c) {
		return false
	}
	if !c.WebGL2 {
		return true // WebGL 1 allows every filterable texture format (NPOT is the caller's check)
	}
	switch f.Base {
	case LUMINANCE, ALPHA, LUMINANCE_ALPHA:
		return true
	}
	return f.ColorRenderable(c)
}

// GenerateMipmap fills levels base+1 .. q of every face from the base
// level with a box filter (2x2, or 2x2x2 for 3D; layers of 2D arrays are
// filtered separately), in linear space for sRGB formats. Mutable textures
// get new images (replacing old ones); immutable ones are written in place
// up to their last level. Errors: InvalidOperation when the base level is
// missing, the cube is not cube complete or the format is not suitable
// (see CanGenerateMipmap; the caller adds the WebGL 1 NPOT rule).
func (t *Texture) GenerateMipmap(c Caps) error {
	base, _ := t.levelRange()
	b0 := t.Image(0, base)
	if b0 == nil {
		return InvalidOperation
	}
	if !CanGenerateMipmap(c, b0.Fmt) {
		return InvalidOperation
	}
	if t.Target == TargetCube {
		if b0.W != b0.H {
			return InvalidOperation
		}
		for fc := 1; fc < 6; fc++ {
			im := t.Image(fc, base)
			if im == nil || im.W != b0.W || im.H != b0.H || im.Fmt != b0.Fmt {
				return InvalidOperation
			}
		}
	}
	q := t.lastLevel()
	is3D := t.Target == Target3D
	for fc := 0; fc < t.Faces(); fc++ {
		prev := t.Image(fc, base)
		for l := base + 1; l <= q; l++ {
			w, h, d := max(1, prev.W/2), max(1, prev.H/2), prev.D
			if is3D {
				d = max(1, prev.D/2)
			}
			var next *Image
			if t.immutable > 0 {
				next = t.faces[fc][l]
				if next == nil {
					break
				}
			} else {
				var err error
				next, err = NewImage(prev.Fmt, prev.Internal, w, h, d)
				if err != nil {
					return err
				}
				t.faces[fc][l] = next
			}
			downsample(next, prev, is3D)
			prev = next
		}
	}
	return nil
}

// downsample box-filters src into dst (dst is about half of src in x, y
// and, for 3D, z; odd sizes clamp the second tap).
func downsample(dst, src *Image, is3D bool) {
	f := src.Fmt
	if f.Internal == RGBA8 && !is3D {
		downsampleRGBA8(dst, src)
		return
	}
	sb := f.Bytes
	for z := 0; z < dst.D; z++ {
		z0, z1 := z, z
		if is3D {
			z0, z1 = min(2*z, src.D-1), min(2*z+1, src.D-1)
		}
		for y := 0; y < dst.H; y++ {
			y0, y1 := min(2*y, src.H-1), min(2*y+1, src.H-1)
			for x := 0; x < dst.W; x++ {
				x0, x1 := min(2*x, src.W-1), min(2*x+1, src.W-1)
				var acc [4]float32
				n := float32(0)
				for _, zz := range [2]int{z0, z1} {
					for _, yy := range [2]int{y0, y1} {
						for _, xx := range [2]int{x0, x1} {
							o := src.Offset(xx, yy, zz)
							v := f.LoadLinear(src.Data[o : o+sb])
							acc[0] += v[0]
							acc[1] += v[1]
							acc[2] += v[2]
							acc[3] += v[3]
							n++
						}
					}
					if !is3D {
						break
					}
				}
				for i := range acc {
					acc[i] /= n
				}
				o := dst.Offset(x, y, z)
				dst.Fmt.StoreLinear(dst.Data[o:o+sb], acc)
			}
		}
	}
}

func downsampleRGBA8(dst, src *Image) {
	for z := 0; z < dst.D; z++ {
		for y := 0; y < dst.H; y++ {
			y0, y1 := min(2*y, src.H-1), min(2*y+1, src.H-1)
			r0 := src.Data[src.Offset(0, y0, z):]
			r1 := src.Data[src.Offset(0, y1, z):]
			drow := dst.Data[dst.Offset(0, y, z):]
			for x := 0; x < dst.W; x++ {
				x0, x1 := 4*min(2*x, src.W-1), 4*min(2*x+1, src.W-1)
				for k := 0; k < 4; k++ {
					s := uint32(r0[x0+k]) + uint32(r0[x1+k]) + uint32(r1[x0+k]) + uint32(r1[x1+k])
					drow[4*x+k] = byte((s + 2) / 4)
				}
			}
		}
	}
}
