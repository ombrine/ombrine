package spell

import "testing"

// Regression cases found while tuning suggestions on real dictionaries
// (SPELL_DICT_DIR; skipped otherwise).
func TestRealRegressions(t *testing.T) {
	d := loadReal(t, "fr_FR/dictionaries/fr.aff", "fr_FR/dictionaries/fr.dic")
	if got := d.Suggest("apeller", 5); len(got) == 0 || got[0] != "appeler" {
		t.Errorf("Suggest(apeller) = %q", got)
	}
}
