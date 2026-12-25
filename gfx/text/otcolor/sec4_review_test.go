package otcolor

import (
	"encoding/binary"
	"testing"
)

// FONT-6 [High]: COLR v0 Layers must cap the number of layers returned per glyph.
func TestSec4COLRv0LayerCountCapped(t *testing.T) {
	const numLayers = 20000
	// COLR v0 header (14 bytes) + 1 BaseGlyphRecord (6 bytes) + numLayers LayerRecords (4*numLayers bytes)
	buf := make([]byte, 14+6+4*numLayers)
	binary.BigEndian.PutUint16(buf[0:], 0)          // version 0
	binary.BigEndian.PutUint16(buf[2:], 1)          // numBaseGlyphRecords
	binary.BigEndian.PutUint32(buf[4:], 14)         // baseGlyphRecordsOffset
	binary.BigEndian.PutUint32(buf[8:], 20)         // layerRecordsOffset
	binary.BigEndian.PutUint16(buf[12:], numLayers) // numLayerRecords
	// BaseGlyphRecord: gid=1, firstLayerIndex=0, numLayers=20000
	binary.BigEndian.PutUint16(buf[14:], 1)
	binary.BigEndian.PutUint16(buf[16:], 0)
	binary.BigEndian.PutUint16(buf[18:], numLayers)

	c, err := ParseCOLR(buf)
	if err != nil {
		t.Fatalf("ParseCOLR: %v", err)
	}
	layers := c.Layers(1)
	t.Logf("COLR.Layers returned %d layers (table had %d)", len(layers), numLayers)
	if len(layers) > 1024 {
		t.Errorf("COLR.Layers returned %d layers (> 1024 cap)", len(layers))
	}
}
