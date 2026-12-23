//go:build windows

package mf

import "testing"

// TestEnumDiagnostics logs what MFTEnumEx returns with several flag sets.
func TestEnumDiagnostics(t *testing.T) {
	w, err := newWorker()
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	err = w.do(probeTimeout, func() error {
		if err := startup(); err != nil {
			return err
		}
		in := regType{MFMediaType_Video, MFVideoFormat_H264}
		for _, fl := range []uint32{enumSync | enumLocal | enumSortFilter, enumSync, 0x3f, enumHardware | enumAsync} {
			list, err := enumMFTs(&MFT_CATEGORY_VIDEO_DECODER, fl, &in, nil)
			var names []string
			for _, a := range list {
				names = append(names, a.getString(&MFT_FRIENDLY_NAME_Attribute))
			}
			releaseAll(list)
			t.Logf("decoders flags %#x: err %v, %q", fl, err, names)
		}
		all, err := enumMFTs(&MFT_CATEGORY_VIDEO_DECODER, 0x3f, nil, nil)
		var an []string
		for _, a := range all {
			an = append(an, a.getString(&MFT_FRIENDLY_NAME_Attribute))
		}
		releaseAll(all)
		t.Logf("all video decoders: %v %q", err, an)
		out := regType{MFMediaType_Video, MFVideoFormat_H264}
		list, err := enumMFTs(&MFT_CATEGORY_VIDEO_ENCODER, 0x3f, nil, &out)
		var names []string
		for _, a := range list {
			names = append(names, a.getString(&MFT_FRIENDLY_NAME_Attribute))
		}
		releaseAll(list)
		t.Logf("encoders: err %v, %q", err, names)
		tr, err := coCreate(&CLSID_MSH264DecoderMFT, &IID_IMFTransform)
		t.Logf("CoCreate MS H.264 decoder: %v", err)
		tr.release()
		tr, err = coCreate(&CLSID_MSH264EncoderMFT, &IID_IMFTransform)
		t.Logf("CoCreate MS H.264 encoder: %v", err)
		tr.release()
		p, err := decoderProfiles()
		t.Logf("DXVA profiles: %v %v", p, err)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
