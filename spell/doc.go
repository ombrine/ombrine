// Package spell is a Hunspell-compatible spell checker: it reads
// Hunspell/MySpell .aff and .dic files (as shipped by LibreOffice and
// Firefox), checks words against them and suggests corrections.
//
// Supported .aff features: SET (any encoding golang.org/x/text knows),
// FLAG (short, long, num, UTF-8) and AF aliases, PFX/SFX with conditions,
// strip strings, continuation classes (twofold suffixes) and cross
// products, NEEDAFFIX, CIRCUMFIX, KEEPCASE, FORBIDDENWORD, NOSUGGEST,
// ONLYINCOMPOUND, FORCEUCASE, FULLSTRIP, IGNORE, ICONV/OCONV, BREAK,
// CHECKSHARPS, compounding (COMPOUNDFLAG, COMPOUNDBEGIN/MIDDLE/END,
// COMPOUNDMIN, COMPOUNDWORDMAX, COMPOUNDPERMITFLAG, COMPOUNDFORBIDFLAG,
// COMPOUNDROOT, COMPOUNDRULE, CHECKCOMPOUNDDUP/TRIPLE/CASE/REP,
// SIMPLIFIEDTRIPLE, simple CHECKCOMPOUNDPATTERN) and the suggestion
// tables REP, MAP, KEY and TRY (plus MAXNGRAMSUGS, NOSPLITSUGS, MAXDIFF,
// ONLYMAXDIFF). Morphological fields are parsed and ignored;
// COMPLEXPREFIXES and the Hungarian-specific rules are not implemented.
//
// API:
//
//	d, err := spell.Load(aff, dic)         // or LoadLimits(aff, dic, lim)
//	d.Check("word")                        // goroutine-safe, a few µs
//	d.Suggest("wrod", 8)                   // ranked corrections, < 50 ms
//	spell.Words(text)                      // UAX #29 words to check
//	c := spell.NewChecker(dicts, personal, ignored) // several languages + user words
//	m := spell.NewManager(cfg)             // download, verify, load, prefs
//
// .aff and .dic files are untrusted input: parsing is bounded (Limits),
// never panics, and checking and suggesting have work budgets.
package spell
