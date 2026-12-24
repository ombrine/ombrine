// CLDR data: Unicode-3.0 licence; see THIRD_PARTY_NOTICES.md.

package js

// Locale data for Intl (CLDR-derived, abridged). Languages with data:
// en fr de es it pt nl ja zh ko ru ar; other locales resolve to these by
// language or fall back to en. Regional variants override a few fields.

type intlLocale struct {
	lang string

	// numbers
	dec, grp     string
	minGrp       int    // minimum grouping digits
	pct          string // percent pattern, {0} = number
	cur          string // currency pattern, {0} = number, ¤ = symbol
	curCode      string // pattern with an ISO code (spacing differs)
	acc          string // accounting negative pattern ("" = like cur with minus)
	nu           string // default numbering system
	compactShort [12]string
	compactLong  [12]string // "" = fall back to short
	exp          string     // exponent separator
	infinity     string
	nan          string
	key          string // locale data key (set by ldata)
	grp2         int    // secondary grouping size (0 = like the primary, 3)
	signMark     string // bidi mark before signs (ar: LRM for latn, ALM for arab)
	pctSym       string // percent sign ("" = "%")
	curNeg       string // negative currency pattern, "-" = sign ("" = sign first)
	curDec       string // currency decimal separator ("" = dec)
	curGrp       string // currency grouping separator ("" = grp)
	rangeSep     string // formatRange separator ("" = "–")

	// dates
	months   [3][12]string  // wide, abbreviated, narrow (format context)
	monthsSA *[3][12]string // stand-alone forms, if different
	days     [3][7]string   // wide, abbreviated, narrow; Sunday first
	ampm     [2]string
	eras     [3][2]string // narrow, abbreviated, wide: [BC, AD]
	dateFmt  [4]string    // full, long, medium, short
	timeFmt  [4]string    // full, long, medium, short (H/h per locale)
	dtJoin   [4]string    // date+time joining pattern per date style ({1} date, {0} time)
	skel     map[string]string
	h12      bool // default hour cycle h12 (else h23)
	hourFmt  string

	// relative time: unit -> [past, future] patterns per plural form, "{0}" number
	rel     map[string][2]map[string]string
	relAuto map[string]map[int]string // unit -> offset -> word (numeric:"auto")

	// lists: [and, or, unit] × [start/middle sep, end sep, two sep]
	list [3][3]string
}

var intlEnMonths = [3][12]string{
	{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
	{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
	{"J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"},
}

var intlNumMonthsCJK = func(suffix string) [3][12]string {
	var m [3][12]string
	for i := 0; i < 12; i++ {
		s := itoa(i+1) + suffix
		m[0][i], m[1][i] = s, s
		m[2][i] = itoa(i + 1)
	}
	return m
}

func relSimple(units map[string][4]string) map[string][2]map[string]string {
	// units: name -> [past one, past other, future one, future other]
	out := map[string][2]map[string]string{}
	for u, p := range units {
		out[u] = [2]map[string]string{{"one": p[0], "other": p[1]}, {"one": p[2], "other": p[3]}}
	}
	return out
}

var intlLocales = map[string]*intlLocale{
	"en": {
		lang: "en", dec: ".", grp: ",", minGrp: 1, pct: "{0}%", cur: "¤{0}", curCode: "¤\u00a0{0}", acc: "(¤{0})", nu: "latn",
		compactShort: [12]string{"0K", "00K", "000K", "0M", "00M", "000M", "0B", "00B", "000B", "0T", "00T", "000T"},
		compactLong:  [12]string{"0 thousand", "00 thousand", "000 thousand", "0 million", "00 million", "000 million", "0 billion", "00 billion", "000 billion", "0 trillion", "00 trillion", "000 trillion"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: intlEnMonths,
		days: [3][7]string{
			{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"},
			{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"},
			{"S", "M", "T", "W", "T", "F", "S"},
		},
		ampm:    [2]string{"AM", "PM"},
		eras:    [3][2]string{{"B", "A"}, {"BC", "AD"}, {"Before Christ", "Anno Domini"}},
		dateFmt: [4]string{"EEEE, MMMM d, y", "MMMM d, y", "MMM d, y", "M/d/yy"},
		timeFmt: [4]string{"h:mm:ss a zzzz", "h:mm:ss a z", "h:mm:ss a", "h:mm a"},
		dtJoin:  [4]string{"{1} 'at' {0}", "{1} 'at' {0}", "{1}, {0}", "{1}, {0}"},
		skel: map[string]string{
			"yMd": "M/d/y", "yMMMd": "MMM d, y", "yMMMMd": "MMMM d, y", "yMEd": "EEE, M/d/y", "yMMMEd": "EEE, MMM d, y", "yMMMMEd": "EEEE, MMMM d, y",
			"Md": "M/d", "MMMd": "MMM d", "MMMMd": "MMMM d", "MEd": "EEE, M/d", "MMMEd": "EEE, MMM d", "MMMMEd": "EEEE, MMMM d",
			"yM": "M/y", "yMMM": "MMM y", "yMMMM": "MMMM y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "d EEE", "E": "ccc",
		},
		h12: true, hourFmt: "h a",
		rel: relSimple(map[string][4]string{
			"year": {"{0} year ago", "{0} years ago", "in {0} year", "in {0} years"}, "quarter": {"{0} quarter ago", "{0} quarters ago", "in {0} quarter", "in {0} quarters"},
			"month": {"{0} month ago", "{0} months ago", "in {0} month", "in {0} months"}, "week": {"{0} week ago", "{0} weeks ago", "in {0} week", "in {0} weeks"},
			"day": {"{0} day ago", "{0} days ago", "in {0} day", "in {0} days"}, "hour": {"{0} hour ago", "{0} hours ago", "in {0} hour", "in {0} hours"},
			"minute": {"{0} minute ago", "{0} minutes ago", "in {0} minute", "in {0} minutes"}, "second": {"{0} second ago", "{0} seconds ago", "in {0} second", "in {0} seconds"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "last year", 0: "this year", 1: "next year"}, "quarter": {-1: "last quarter", 0: "this quarter", 1: "next quarter"},
			"month": {-1: "last month", 0: "this month", 1: "next month"}, "week": {-1: "last week", 0: "this week", 1: "next week"},
			"day": {-1: "yesterday", 0: "today", 1: "tomorrow"}, "hour": {0: "this hour"}, "minute": {0: "this minute"}, "second": {0: "now"},
		},
		list: [3][3]string{{", ", ", and ", " and "}, {", ", ", or ", " or "}, {", ", ", ", ", "}},
	},
	"fr": {
		lang: "fr", dec: ",", grp: "\u202f", minGrp: 1, pct: "{0}\u00a0%", cur: "{0}\u00a0¤", curCode: "{0}\u00a0¤", acc: "({0}\u00a0¤)", nu: "latn",
		compactShort: [12]string{"0\u00a0k", "00\u00a0k", "000\u00a0k", "0\u00a0M", "00\u00a0M", "000\u00a0M", "0\u00a0Md", "00\u00a0Md", "000\u00a0Md", "0\u00a0Bn", "00\u00a0Bn", "000\u00a0Bn"},
		compactLong:  [12]string{"0 mille", "00 mille", "000 mille", "0 million", "00 millions", "000 millions", "0 milliard", "00 milliards", "000 milliards", "0 billion", "00 billions", "000 billions"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: [3][12]string{
			{"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"},
			{"janv.", "févr.", "mars", "avr.", "mai", "juin", "juil.", "août", "sept.", "oct.", "nov.", "déc."},
			{"J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"},
		},
		days: [3][7]string{
			{"dimanche", "lundi", "mardi", "mercredi", "jeudi", "vendredi", "samedi"},
			{"dim.", "lun.", "mar.", "mer.", "jeu.", "ven.", "sam."},
			{"D", "L", "M", "M", "J", "V", "S"},
		},
		ampm:    [2]string{"AM", "PM"},
		eras:    [3][2]string{{"av. J.-C.", "ap. J.-C."}, {"av. J.-C.", "ap. J.-C."}, {"avant Jésus-Christ", "après Jésus-Christ"}},
		dateFmt: [4]string{"EEEE d MMMM y", "d MMMM y", "d MMM y", "dd/MM/y"},
		timeFmt: [4]string{"HH:mm:ss zzzz", "HH:mm:ss z", "HH:mm:ss", "HH:mm"},
		dtJoin:  [4]string{"{1} 'à' {0}", "{1} 'à' {0}", "{1}, {0}", "{1} {0}"},
		skel: map[string]string{
			"yMd": "dd/MM/y", "yMMMd": "d MMM y", "yMMMMd": "d MMMM y", "yMEd": "EEE dd/MM/y", "yMMMEd": "EEE d MMM y", "yMMMMEd": "EEEE d MMMM y",
			"Md": "dd/MM", "MMMd": "d MMM", "MMMMd": "d MMMM", "MEd": "EEE dd/MM", "MMMEd": "EEE d MMM", "MMMMEd": "EEEE d MMMM",
			"yM": "MM/y", "yMMM": "MMM y", "yMMMM": "MMMM y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE d", "E": "EEE",
		},
		hourFmt: "HH\u00a0'h'",
		rel: relSimple(map[string][4]string{
			"year": {"il y a {0} an", "il y a {0} ans", "dans {0} an", "dans {0} ans"}, "quarter": {"il y a {0} trimestre", "il y a {0} trimestres", "dans {0} trimestre", "dans {0} trimestres"},
			"month": {"il y a {0} mois", "il y a {0} mois", "dans {0} mois", "dans {0} mois"}, "week": {"il y a {0} semaine", "il y a {0} semaines", "dans {0} semaine", "dans {0} semaines"},
			"day": {"il y a {0} jour", "il y a {0} jours", "dans {0} jour", "dans {0} jours"}, "hour": {"il y a {0} heure", "il y a {0} heures", "dans {0} heure", "dans {0} heures"},
			"minute": {"il y a {0} minute", "il y a {0} minutes", "dans {0} minute", "dans {0} minutes"}, "second": {"il y a {0} seconde", "il y a {0} secondes", "dans {0} seconde", "dans {0} secondes"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "l’année dernière", 0: "cette année", 1: "l’année prochaine"}, "month": {-1: "le mois dernier", 0: "ce mois-ci", 1: "le mois prochain"},
			"week": {-1: "la semaine dernière", 0: "cette semaine", 1: "la semaine prochaine"}, "day": {-2: "avant-hier", -1: "hier", 0: "aujourd’hui", 1: "demain", 2: "après-demain"},
			"second": {0: "maintenant"},
		},
		list: [3][3]string{{", ", " et ", " et "}, {", ", " ou ", " ou "}, {", ", " et ", " et "}},
	},
	"de": {
		lang: "de", dec: ",", grp: ".", minGrp: 1, pct: "{0}\u00a0%", cur: "{0}\u00a0¤", curCode: "{0}\u00a0¤", acc: "-{0}\u00a0¤", nu: "latn",
		compactShort: [12]string{"", "", "", "0\u00a0Mio'.'", "00\u00a0Mio'.'", "000\u00a0Mio'.'", "0\u00a0Mrd'.'", "00\u00a0Mrd'.'", "000\u00a0Mrd'.'", "0\u00a0Bio'.'", "00\u00a0Bio'.'", "000\u00a0Bio'.'"},
		compactLong:  [12]string{"0 Tausend", "00 Tausend", "000 Tausend", "0 Millionen", "00 Millionen", "000 Millionen", "0 Milliarden", "00 Milliarden", "000 Milliarden", "0 Billionen", "00 Billionen", "000 Billionen"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: [3][12]string{
			{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"},
			{"Jan.", "Feb.", "März", "Apr.", "Mai", "Juni", "Juli", "Aug.", "Sept.", "Okt.", "Nov.", "Dez."},
			{"J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"},
		},
		days: [3][7]string{
			{"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"},
			{"So.", "Mo.", "Di.", "Mi.", "Do.", "Fr.", "Sa."},
			{"S", "M", "D", "M", "D", "F", "S"},
		},
		ampm:    [2]string{"AM", "PM"},
		eras:    [3][2]string{{"v. Chr.", "n. Chr."}, {"v. Chr.", "n. Chr."}, {"v. Chr.", "n. Chr."}},
		dateFmt: [4]string{"EEEE, d. MMMM y", "d. MMMM y", "dd.MM.y", "dd.MM.yy"},
		timeFmt: [4]string{"HH:mm:ss zzzz", "HH:mm:ss z", "HH:mm:ss", "HH:mm"},
		dtJoin:  [4]string{"{1} 'um' {0}", "{1} 'um' {0}", "{1}, {0}", "{1}, {0}"},
		skel: map[string]string{
			"yMd": "d.M.y", "yMMMd": "d. MMM y", "yMMMMd": "d. MMMM y", "yMEd": "EEE, d.M.y", "yMMMEd": "EEE, d. MMM y", "yMMMMEd": "EEEE, d. MMMM y",
			"Md": "d.M.", "MMMd": "d. MMM", "MMMMd": "d. MMMM", "MEd": "EEE, d.M.", "MMMEd": "EEE, d. MMM", "MMMMEd": "EEEE, d. MMMM",
			"yM": "M/y", "yMMM": "MMM y", "yMMMM": "MMMM y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE, d.", "E": "ccc",
		},
		hourFmt: "HH 'Uhr'",
		rel: relSimple(map[string][4]string{
			"year": {"vor {0} Jahr", "vor {0} Jahren", "in {0} Jahr", "in {0} Jahren"}, "quarter": {"vor {0} Quartal", "vor {0} Quartalen", "in {0} Quartal", "in {0} Quartalen"},
			"month": {"vor {0} Monat", "vor {0} Monaten", "in {0} Monat", "in {0} Monaten"}, "week": {"vor {0} Woche", "vor {0} Wochen", "in {0} Woche", "in {0} Wochen"},
			"day": {"vor {0} Tag", "vor {0} Tagen", "in {0} Tag", "in {0} Tagen"}, "hour": {"vor {0} Stunde", "vor {0} Stunden", "in {0} Stunde", "in {0} Stunden"},
			"minute": {"vor {0} Minute", "vor {0} Minuten", "in {0} Minute", "in {0} Minuten"}, "second": {"vor {0} Sekunde", "vor {0} Sekunden", "in {0} Sekunde", "in {0} Sekunden"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "letztes Jahr", 0: "dieses Jahr", 1: "nächstes Jahr"}, "month": {-1: "letzten Monat", 0: "diesen Monat", 1: "nächsten Monat"},
			"week": {-1: "letzte Woche", 0: "diese Woche", 1: "nächste Woche"}, "day": {-2: "vorgestern", -1: "gestern", 0: "heute", 1: "morgen", 2: "übermorgen"},
			"second": {0: "jetzt"},
		},
		list: [3][3]string{{", ", " und ", " und "}, {", ", " oder ", " oder "}, {", ", " und ", " und "}},
	},
	"es": {
		lang: "es", dec: ",", grp: ".", minGrp: 2, pct: "{0}\u00a0%", rangeSep: "-", cur: "{0}\u00a0¤", curCode: "{0}\u00a0¤", acc: "-{0}\u00a0¤", nu: "latn",
		compactShort: [12]string{"0\u00a0mil", "00\u00a0mil", "000\u00a0mil", "0\u00a0M", "00\u00a0M", "000\u00a0M", "0000\u00a0M", "00\u00a0mil\u00a0M", "000\u00a0mil\u00a0M", "0\u00a0B", "00\u00a0B", "000\u00a0B"},
		compactLong:  [12]string{"0 mil", "00 mil", "000 mil", "0 millones", "00 millones", "000 millones", "0 mil millones", "00 mil millones", "000 mil millones", "0 billones", "00 billones", "000 billones"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: [3][12]string{
			{"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"},
			{"ene", "feb", "mar", "abr", "may", "jun", "jul", "ago", "sept", "oct", "nov", "dic"},
			{"E", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"},
		},
		days: [3][7]string{
			{"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"},
			{"dom", "lun", "mar", "mié", "jue", "vie", "sáb"},
			{"D", "L", "M", "X", "J", "V", "S"},
		},
		ampm:    [2]string{"a.\u00a0m.", "p.\u00a0m."},
		eras:    [3][2]string{{"a. C.", "d. C."}, {"a. C.", "d. C."}, {"antes de Cristo", "después de Cristo"}},
		dateFmt: [4]string{"EEEE, d 'de' MMMM 'de' y", "d 'de' MMMM 'de' y", "d MMM y", "d/M/yy"},
		timeFmt: [4]string{"H:mm:ss (zzzz)", "H:mm:ss z", "H:mm:ss", "H:mm"},
		dtJoin:  [4]string{"{1}, {0}", "{1}, {0}", "{1}, {0}", "{1}, {0}"},
		skel: map[string]string{
			"yMd": "d/M/y", "yMMMd": "d MMM y", "yMMMMd": "d 'de' MMMM 'de' y", "yMEd": "EEE, d/M/y", "yMMMEd": "EEE, d MMM y", "yMMMMEd": "EEEE, d 'de' MMMM 'de' y",
			"Md": "d/M", "MMMd": "d MMM", "MMMMd": "d 'de' MMMM", "MEd": "EEE, d/M", "MMMEd": "EEE, d MMM", "MMMMEd": "EEEE, d 'de' MMMM",
			"yM": "M/y", "yMMM": "MMM y", "yMMMM": "MMMM 'de' y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE d", "E": "ccc",
		},
		hourFmt: "H",
		rel: relSimple(map[string][4]string{
			"year": {"hace {0} año", "hace {0} años", "dentro de {0} año", "dentro de {0} años"}, "quarter": {"hace {0} trimestre", "hace {0} trimestres", "dentro de {0} trimestre", "dentro de {0} trimestres"},
			"month": {"hace {0} mes", "hace {0} meses", "dentro de {0} mes", "dentro de {0} meses"}, "week": {"hace {0} semana", "hace {0} semanas", "dentro de {0} semana", "dentro de {0} semanas"},
			"day": {"hace {0} día", "hace {0} días", "dentro de {0} día", "dentro de {0} días"}, "hour": {"hace {0} hora", "hace {0} horas", "dentro de {0} hora", "dentro de {0} horas"},
			"minute": {"hace {0} minuto", "hace {0} minutos", "dentro de {0} minuto", "dentro de {0} minutos"}, "second": {"hace {0} segundo", "hace {0} segundos", "dentro de {0} segundo", "dentro de {0} segundos"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "el año pasado", 0: "este año", 1: "el próximo año"}, "month": {-1: "el mes pasado", 0: "este mes", 1: "el próximo mes"},
			"week": {-1: "la semana pasada", 0: "esta semana", 1: "la próxima semana"}, "day": {-2: "anteayer", -1: "ayer", 0: "hoy", 1: "mañana", 2: "pasado mañana"},
			"second": {0: "ahora"},
		},
		list: [3][3]string{{", ", " y ", " y "}, {", ", " o ", " o "}, {", ", " y ", " y "}},
	},
	"it": {
		lang: "it", dec: ",", grp: ".", minGrp: 2, pct: "{0}%", rangeSep: "-", cur: "{0}\u00a0¤", curCode: "{0}\u00a0¤", acc: "-{0}\u00a0¤", nu: "latn",
		compactShort: [12]string{"0K", "00K", "000K", "0\u00a0Mln", "00\u00a0Mln", "000\u00a0Mln", "0\u00a0Mld", "00\u00a0Mld", "000\u00a0Mld", "0\u00a0Bln", "00\u00a0Bln", "000\u00a0Bln"},
		compactLong:  [12]string{"0 mila", "00 mila", "000 mila", "0 milioni", "00 milioni", "000 milioni", "0 miliardi", "00 miliardi", "000 miliardi", "0 mila miliardi", "00 mila miliardi", "000 mila miliardi"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: [3][12]string{
			{"gennaio", "febbraio", "marzo", "aprile", "maggio", "giugno", "luglio", "agosto", "settembre", "ottobre", "novembre", "dicembre"},
			{"gen", "feb", "mar", "apr", "mag", "giu", "lug", "ago", "set", "ott", "nov", "dic"},
			{"G", "F", "M", "A", "M", "G", "L", "A", "S", "O", "N", "D"},
		},
		days: [3][7]string{
			{"domenica", "lunedì", "martedì", "mercoledì", "giovedì", "venerdì", "sabato"},
			{"dom", "lun", "mar", "mer", "gio", "ven", "sab"},
			{"D", "L", "M", "M", "G", "V", "S"},
		},
		ampm:    [2]string{"AM", "PM"},
		eras:    [3][2]string{{"aC", "dC"}, {"a.C.", "d.C."}, {"avanti Cristo", "dopo Cristo"}},
		dateFmt: [4]string{"EEEE d MMMM y", "d MMMM y", "d MMM y", "dd/MM/yy"},
		timeFmt: [4]string{"HH:mm:ss zzzz", "HH:mm:ss z", "HH:mm:ss", "HH:mm"},
		dtJoin:  [4]string{"{1} 'alle ore' {0}", "{1} 'alle ore' {0}", "{1}, {0}", "{1}, {0}"},
		skel: map[string]string{
			"yMd": "d/M/y", "yMMMd": "d MMM y", "yMMMMd": "d MMMM y", "yMEd": "EEE d/M/y", "yMMMEd": "EEE d MMM y", "yMMMMEd": "EEEE d MMMM y",
			"Md": "d/M", "MMMd": "d MMM", "MMMMd": "d MMMM", "MEd": "EEE d/M", "MMMEd": "EEE d MMM", "MMMMEd": "EEEE d MMMM",
			"yM": "M/y", "yMMM": "MMM y", "yMMMM": "MMMM y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE d", "E": "ccc",
		},
		hourFmt: "HH",
		rel: relSimple(map[string][4]string{
			"year": {"{0} anno fa", "{0} anni fa", "tra {0} anno", "tra {0} anni"}, "quarter": {"{0} trimestre fa", "{0} trimestri fa", "tra {0} trimestre", "tra {0} trimestri"},
			"month": {"{0} mese fa", "{0} mesi fa", "tra {0} mese", "tra {0} mesi"}, "week": {"{0} settimana fa", "{0} settimane fa", "tra {0} settimana", "tra {0} settimane"},
			"day": {"{0} giorno fa", "{0} giorni fa", "tra {0} giorno", "tra {0} giorni"}, "hour": {"{0} ora fa", "{0} ore fa", "tra {0} ora", "tra {0} ore"},
			"minute": {"{0} minuto fa", "{0} minuti fa", "tra {0} minuto", "tra {0} minuti"}, "second": {"{0} secondo fa", "{0} secondi fa", "tra {0} secondo", "tra {0} secondi"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "anno scorso", 0: "quest’anno", 1: "anno prossimo"}, "month": {-1: "mese scorso", 0: "questo mese", 1: "mese prossimo"},
			"week": {-1: "settimana scorsa", 0: "questa settimana", 1: "settimana prossima"}, "day": {-2: "l’altro ieri", -1: "ieri", 0: "oggi", 1: "domani", 2: "dopodomani"},
			"second": {0: "ora"},
		},
		list: [3][3]string{{", ", " e ", " e "}, {", ", " o ", " o "}, {", ", " e ", " e "}},
	},
	"pt": {
		lang: "pt", dec: ",", grp: ".", minGrp: 1, pct: "{0}%", cur: "¤\u00a0{0}", curCode: "¤\u00a0{0}", acc: "-¤\u00a0{0}", nu: "latn",
		compactShort: [12]string{"0\u00a0mil", "00\u00a0mil", "000\u00a0mil", "0\u00a0mi", "00\u00a0mi", "000\u00a0mi", "0\u00a0bi", "00\u00a0bi", "000\u00a0bi", "0\u00a0tri", "00\u00a0tri", "000\u00a0tri"},
		compactLong:  [12]string{"0 mil", "00 mil", "000 mil", "0 milhões", "00 milhões", "000 milhões", "0 bilhões", "00 bilhões", "000 bilhões", "0 trilhões", "00 trilhões", "000 trilhões"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: [3][12]string{
			{"janeiro", "fevereiro", "março", "abril", "maio", "junho", "julho", "agosto", "setembro", "outubro", "novembro", "dezembro"},
			{"jan.", "fev.", "mar.", "abr.", "mai.", "jun.", "jul.", "ago.", "set.", "out.", "nov.", "dez."},
			{"J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"},
		},
		days: [3][7]string{
			{"domingo", "segunda-feira", "terça-feira", "quarta-feira", "quinta-feira", "sexta-feira", "sábado"},
			{"dom.", "seg.", "ter.", "qua.", "qui.", "sex.", "sáb."},
			{"D", "S", "T", "Q", "Q", "S", "S"},
		},
		ampm:    [2]string{"AM", "PM"},
		eras:    [3][2]string{{"a.C.", "d.C."}, {"a.C.", "d.C."}, {"antes de Cristo", "depois de Cristo"}},
		dateFmt: [4]string{"EEEE, d 'de' MMMM 'de' y", "d 'de' MMMM 'de' y", "d 'de' MMM 'de' y", "dd/MM/y"},
		timeFmt: [4]string{"HH:mm:ss zzzz", "HH:mm:ss z", "HH:mm:ss", "HH:mm"},
		dtJoin:  [4]string{"{1} {0}", "{1} {0}", "{1}, {0}", "{1}, {0}"},
		skel: map[string]string{
			"yMd": "dd/MM/y", "yMMMd": "d 'de' MMM 'de' y", "yMMMMd": "d 'de' MMMM 'de' y", "yMEd": "EEE, dd/MM/y", "yMMMEd": "EEE, d 'de' MMM 'de' y", "yMMMMEd": "EEEE, d 'de' MMMM 'de' y",
			"Md": "d/M", "MMMd": "d 'de' MMM", "MMMMd": "d 'de' MMMM", "MEd": "EEE, dd/MM", "MMMEd": "EEE, d 'de' MMM", "MMMMEd": "EEEE, d 'de' MMMM",
			"yM": "MM/y", "yMMM": "MMM 'de' y", "yMMMM": "MMMM 'de' y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE, d", "E": "ccc",
		},
		hourFmt: "HH",
		rel: relSimple(map[string][4]string{
			"year": {"há {0} ano", "há {0} anos", "em {0} ano", "em {0} anos"}, "quarter": {"há {0} trimestre", "há {0} trimestres", "em {0} trimestre", "em {0} trimestres"},
			"month": {"há {0} mês", "há {0} meses", "em {0} mês", "em {0} meses"}, "week": {"há {0} semana", "há {0} semanas", "em {0} semana", "em {0} semanas"},
			"day": {"há {0} dia", "há {0} dias", "em {0} dia", "em {0} dias"}, "hour": {"há {0} hora", "há {0} horas", "em {0} hora", "em {0} horas"},
			"minute": {"há {0} minuto", "há {0} minutos", "em {0} minuto", "em {0} minutos"}, "second": {"há {0} segundo", "há {0} segundos", "em {0} segundo", "em {0} segundos"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "ano passado", 0: "este ano", 1: "próximo ano"}, "month": {-1: "mês passado", 0: "este mês", 1: "próximo mês"},
			"week": {-1: "semana passada", 0: "esta semana", 1: "próxima semana"}, "day": {-2: "anteontem", -1: "ontem", 0: "hoje", 1: "amanhã", 2: "depois de amanhã"},
			"second": {0: "agora"},
		},
		list: [3][3]string{{", ", " e ", " e "}, {", ", " ou ", " ou "}, {", ", " e ", " e "}},
	},
	"nl": {
		lang: "nl", dec: ",", grp: ".", minGrp: 1, pct: "{0}%", rangeSep: "-", curNeg: "¤\u00a0-{0}", cur: "¤\u00a0{0}", curCode: "¤\u00a0{0}", acc: "(¤\u00a0{0})", nu: "latn",
		compactShort: [12]string{"0K", "00K", "000K", "0\u00a0mln'.'", "00\u00a0mln'.'", "000\u00a0mln'.'", "0\u00a0mld'.'", "00\u00a0mld'.'", "000\u00a0mld'.'", "0\u00a0bln'.'", "00\u00a0bln'.'", "000\u00a0bln'.'"},
		compactLong:  [12]string{"0 duizend", "00 duizend", "000 duizend", "0 miljoen", "00 miljoen", "000 miljoen", "0 miljard", "00 miljard", "000 miljard", "0 biljoen", "00 biljoen", "000 biljoen"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: [3][12]string{
			{"januari", "februari", "maart", "april", "mei", "juni", "juli", "augustus", "september", "oktober", "november", "december"},
			{"jan", "feb", "mrt", "apr", "mei", "jun", "jul", "aug", "sep", "okt", "nov", "dec"},
			{"J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"},
		},
		days: [3][7]string{
			{"zondag", "maandag", "dinsdag", "woensdag", "donderdag", "vrijdag", "zaterdag"},
			{"zo", "ma", "di", "wo", "do", "vr", "za"},
			{"Z", "M", "D", "W", "D", "V", "Z"},
		},
		ampm:    [2]string{"a.m.", "p.m."},
		eras:    [3][2]string{{"v.C.", "n.C."}, {"v.Chr.", "n.Chr."}, {"voor Christus", "na Christus"}},
		dateFmt: [4]string{"EEEE d MMMM y", "d MMMM y", "d MMM y", "dd-MM-y"},
		timeFmt: [4]string{"HH:mm:ss zzzz", "HH:mm:ss z", "HH:mm:ss", "HH:mm"},
		dtJoin:  [4]string{"{1} 'om' {0}", "{1} 'om' {0}", "{1}, {0}", "{1}, {0}"},
		skel: map[string]string{
			"yMd": "d-M-y", "yMMMd": "d MMM y", "yMMMMd": "d MMMM y", "yMEd": "EEE d-M-y", "yMMMEd": "EEE d MMM y", "yMMMMEd": "EEEE d MMMM y",
			"Md": "d-M", "MMMd": "d MMM", "MMMMd": "d MMMM", "MEd": "EEE d-M", "MMMEd": "EEE d MMM", "MMMMEd": "EEEE d MMMM",
			"yM": "M-y", "yMMM": "MMM y", "yMMMM": "MMMM y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE d", "E": "ccc",
		},
		hourFmt: "HH",
		rel: relSimple(map[string][4]string{
			"year": {"{0} jaar geleden", "{0} jaar geleden", "over {0} jaar", "over {0} jaar"}, "quarter": {"{0} kwartaal geleden", "{0} kwartalen geleden", "over {0} kwartaal", "over {0} kwartalen"},
			"month": {"{0} maand geleden", "{0} maanden geleden", "over {0} maand", "over {0} maanden"}, "week": {"{0} week geleden", "{0} weken geleden", "over {0} week", "over {0} weken"},
			"day": {"{0} dag geleden", "{0} dagen geleden", "over {0} dag", "over {0} dagen"}, "hour": {"{0} uur geleden", "{0} uur geleden", "over {0} uur", "over {0} uur"},
			"minute": {"{0} minuut geleden", "{0} minuten geleden", "over {0} minuut", "over {0} minuten"}, "second": {"{0} seconde geleden", "{0} seconden geleden", "over {0} seconde", "over {0} seconden"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "vorig jaar", 0: "dit jaar", 1: "volgend jaar"}, "month": {-1: "vorige maand", 0: "deze maand", 1: "volgende maand"},
			"week": {-1: "vorige week", 0: "deze week", 1: "volgende week"}, "day": {-2: "eergisteren", -1: "gisteren", 0: "vandaag", 1: "morgen", 2: "overmorgen"},
			"second": {0: "nu"},
		},
		list: [3][3]string{{", ", " en ", " en "}, {", ", " of ", " of "}, {", ", " en ", " en "}},
	},
	"ru": {
		lang: "ru", dec: ",", grp: "\u00a0", minGrp: 1, pct: "{0}\u00a0%", cur: "{0}\u00a0¤", curCode: "{0}\u00a0¤", acc: "-{0}\u00a0¤", nu: "latn",
		compactShort: [12]string{"0\u00a0тыс'.'", "00\u00a0тыс'.'", "000\u00a0тыс'.'", "0\u00a0млн", "00\u00a0млн", "000\u00a0млн", "0\u00a0млрд", "00\u00a0млрд", "000\u00a0млрд", "0\u00a0трлн", "00\u00a0трлн", "000\u00a0трлн"},
		exp:          "E", infinity: "∞", nan: "не\u00a0число",
		months: [3][12]string{
			{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"},
			{"янв.", "февр.", "мар.", "апр.", "мая", "июн.", "июл.", "авг.", "сент.", "окт.", "нояб.", "дек."},
			{"Я", "Ф", "М", "А", "М", "И", "И", "А", "С", "О", "Н", "Д"},
		},
		monthsSA: &[3][12]string{
			{"январь", "февраль", "март", "апрель", "май", "июнь", "июль", "август", "сентябрь", "октябрь", "ноябрь", "декабрь"},
			{"янв.", "февр.", "март", "апр.", "май", "июнь", "июль", "авг.", "сент.", "окт.", "нояб.", "дек."},
			{"Я", "Ф", "М", "А", "М", "И", "И", "А", "С", "О", "Н", "Д"},
		},
		days: [3][7]string{
			{"воскресенье", "понедельник", "вторник", "среда", "четверг", "пятница", "суббота"},
			{"вс", "пн", "вт", "ср", "чт", "пт", "сб"},
			{"В", "П", "В", "С", "Ч", "П", "С"},
		},
		ampm:    [2]string{"AM", "PM"},
		eras:    [3][2]string{{"до н.э.", "н.э."}, {"до н. э.", "н. э."}, {"до Рождества Христова", "от Рождества Христова"}},
		dateFmt: [4]string{"EEEE, d MMMM y 'г'.", "d MMMM y 'г'.", "d MMM y 'г'.", "dd.MM.y"},
		timeFmt: [4]string{"HH:mm:ss zzzz", "HH:mm:ss z", "HH:mm:ss", "HH:mm"},
		dtJoin:  [4]string{"{1}, {0}", "{1}, {0}", "{1}, {0}", "{1}, {0}"},
		skel: map[string]string{
			"yMd": "dd.MM.y", "yMMMd": "d MMM y 'г'.", "yMMMMd": "d MMMM y 'г'.", "yMEd": "EEE, dd.MM.y", "yMMMEd": "EEE, d MMM y 'г'.", "yMMMMEd": "EEEE, d MMMM y 'г'.",
			"Md": "dd.MM", "MMMd": "d MMM", "MMMMd": "d MMMM", "MEd": "EEE, dd.MM", "MMMEd": "ccc, d MMM", "MMMMEd": "cccc, d MMMM",
			"yM": "MM.y", "yMMM": "LLL y 'г'.", "yMMMM": "LLLL y 'г'.", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE, d", "E": "ccc",
		},
		hourFmt: "HH",
		rel: map[string][2]map[string]string{
			"year":    {{"one": "{0} год назад", "few": "{0} года назад", "many": "{0} лет назад", "other": "{0} года назад"}, {"one": "через {0} год", "few": "через {0} года", "many": "через {0} лет", "other": "через {0} года"}},
			"month":   {{"one": "{0} месяц назад", "few": "{0} месяца назад", "many": "{0} месяцев назад", "other": "{0} месяца назад"}, {"one": "через {0} месяц", "few": "через {0} месяца", "many": "через {0} месяцев", "other": "через {0} месяца"}},
			"week":    {{"one": "{0} неделю назад", "few": "{0} недели назад", "many": "{0} недель назад", "other": "{0} недели назад"}, {"one": "через {0} неделю", "few": "через {0} недели", "many": "через {0} недель", "other": "через {0} недели"}},
			"day":     {{"one": "{0} день назад", "few": "{0} дня назад", "many": "{0} дней назад", "other": "{0} дня назад"}, {"one": "через {0} день", "few": "через {0} дня", "many": "через {0} дней", "other": "через {0} дня"}},
			"hour":    {{"one": "{0} час назад", "few": "{0} часа назад", "many": "{0} часов назад", "other": "{0} часа назад"}, {"one": "через {0} час", "few": "через {0} часа", "many": "через {0} часов", "other": "через {0} часа"}},
			"minute":  {{"one": "{0} минуту назад", "few": "{0} минуты назад", "many": "{0} минут назад", "other": "{0} минуты назад"}, {"one": "через {0} минуту", "few": "через {0} минуты", "many": "через {0} минут", "other": "через {0} минуты"}},
			"second":  {{"one": "{0} секунду назад", "few": "{0} секунды назад", "many": "{0} секунд назад", "other": "{0} секунды назад"}, {"one": "через {0} секунду", "few": "через {0} секунды", "many": "через {0} секунд", "other": "через {0} секунды"}},
			"quarter": {{"one": "{0} квартал назад", "few": "{0} квартала назад", "many": "{0} кварталов назад", "other": "{0} квартала назад"}, {"one": "через {0} квартал", "few": "через {0} квартала", "many": "через {0} кварталов", "other": "через {0} квартала"}},
		},
		relAuto: map[string]map[int]string{
			"year": {-1: "в прошлом году", 0: "в этом году", 1: "в следующем году"}, "month": {-1: "в прошлом месяце", 0: "в этом месяце", 1: "в следующем месяце"},
			"week": {-1: "на прошлой неделе", 0: "на этой неделе", 1: "на следующей неделе"}, "day": {-2: "позавчера", -1: "вчера", 0: "сегодня", 1: "завтра", 2: "послезавтра"},
			"second": {0: "сейчас"},
		},
		list: [3][3]string{{", ", " и ", " и "}, {", ", " или ", " или "}, {", ", " ", " "}},
	},
	"ja": {
		lang: "ja", dec: ".", grp: ",", minGrp: 1, pct: "{0}%", rangeSep: "～", cur: "¤{0}", curCode: "¤\u00a0{0}", acc: "(¤{0})", nu: "latn",
		compactShort: [12]string{"0", "0万", "00万", "000万", "0000万", "0億", "00億", "000億", "0000億", "0兆", "00兆", "000兆"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: intlNumMonthsCJK("月"),
		days: [3][7]string{
			{"日曜日", "月曜日", "火曜日", "水曜日", "木曜日", "金曜日", "土曜日"},
			{"日", "月", "火", "水", "木", "金", "土"},
			{"日", "月", "火", "水", "木", "金", "土"},
		},
		ampm:    [2]string{"午前", "午後"},
		eras:    [3][2]string{{"BC", "AD"}, {"紀元前", "西暦"}, {"紀元前", "西暦"}},
		dateFmt: [4]string{"y年M月d日EEEE", "y年M月d日", "y/MM/dd", "y/MM/dd"},
		timeFmt: [4]string{"H時mm分ss秒 zzzz", "H:mm:ss z", "H:mm:ss", "H:mm"},
		dtJoin:  [4]string{"{1} {0}", "{1} {0}", "{1} {0}", "{1} {0}"},
		skel: map[string]string{
			"yMd": "y/M/d", "yMMMd": "y年M月d日", "yMMMMd": "y年M月d日", "yMEd": "y/M/d(EEE)", "yMMMEd": "y年M月d日(EEE)", "yMMMMEd": "y年M月d日EEEE",
			"Md": "M/d", "MMMd": "M月d日", "MMMMd": "M月d日", "MEd": "M/d(EEE)", "MMMEd": "M月d日(EEE)", "MMMMEd": "M月d日EEEE",
			"yM": "y/M", "yMMM": "y年M月", "yMMMM": "y年M月", "y": "y年", "M": "M月", "MMM": "M月", "MMMM": "M月", "d": "d日", "Ed": "d日(EEE)", "E": "ccc",
		},
		hourFmt: "H時",
		rel: relSimple(map[string][4]string{
			"year": {"{0} 年前", "{0} 年前", "{0} 年後", "{0} 年後"}, "quarter": {"{0} 四半期前", "{0} 四半期前", "{0} 四半期後", "{0} 四半期後"},
			"month": {"{0} か月前", "{0} か月前", "{0} か月後", "{0} か月後"}, "week": {"{0} 週間前", "{0} 週間前", "{0} 週間後", "{0} 週間後"},
			"day": {"{0} 日前", "{0} 日前", "{0} 日後", "{0} 日後"}, "hour": {"{0} 時間前", "{0} 時間前", "{0} 時間後", "{0} 時間後"},
			"minute": {"{0} 分前", "{0} 分前", "{0} 分後", "{0} 分後"}, "second": {"{0} 秒前", "{0} 秒前", "{0} 秒後", "{0} 秒後"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "昨年", 0: "今年", 1: "来年"}, "month": {-1: "先月", 0: "今月", 1: "来月"}, "week": {-1: "先週", 0: "今週", 1: "来週"},
			"day": {-2: "一昨日", -1: "昨日", 0: "今日", 1: "明日", 2: "明後日"}, "second": {0: "今"},
		},
		list: [3][3]string{{"、", "、", "、"}, {"、", "、または", "または"}, {" ", " ", " "}},
	},
	"zh": {
		lang: "zh", dec: ".", grp: ",", minGrp: 1, pct: "{0}%", rangeSep: "-", cur: "¤{0}", curCode: "¤\u00a0{0}", acc: "(¤{0})", nu: "latn",
		compactShort: [12]string{"0", "0万", "00万", "000万", "0000万", "0亿", "00亿", "000亿", "0000亿", "0万亿", "00万亿", "000万亿"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: [3][12]string{
			{"一月", "二月", "三月", "四月", "五月", "六月", "七月", "八月", "九月", "十月", "十一月", "十二月"},
			{"1月", "2月", "3月", "4月", "5月", "6月", "7月", "8月", "9月", "10月", "11月", "12月"},
			{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12"},
		},
		days: [3][7]string{
			{"星期日", "星期一", "星期二", "星期三", "星期四", "星期五", "星期六"},
			{"周日", "周一", "周二", "周三", "周四", "周五", "周六"},
			{"日", "一", "二", "三", "四", "五", "六"},
		},
		ampm:    [2]string{"上午", "下午"},
		eras:    [3][2]string{{"公元前", "公元"}, {"公元前", "公元"}, {"公元前", "公元"}},
		dateFmt: [4]string{"y年M月d日EEEE", "y年M月d日", "y年M月d日", "y/M/d"},
		timeFmt: [4]string{"zzzz HH:mm:ss", "z HH:mm:ss", "HH:mm:ss", "HH:mm"},
		dtJoin:  [4]string{"{1} {0}", "{1} {0}", "{1} {0}", "{1} {0}"},
		skel: map[string]string{
			"yMd": "y/M/d", "yMMMd": "y年M月d日", "yMMMMd": "y年M月d日", "yMEd": "y/M/dEEE", "yMMMEd": "y年M月d日EEE", "yMMMMEd": "y年M月d日EEEE",
			"Md": "M/d", "MMMd": "M月d日", "MMMMd": "M月d日", "MEd": "M/dEEE", "MMMEd": "M月d日EEE", "MMMMEd": "M月d日EEEE",
			"yM": "y/M", "yMMM": "y年M月", "yMMMM": "y年M月", "y": "y年", "M": "M月", "MMM": "LLL", "MMMM": "LLLL", "d": "d日", "Ed": "d日EEE", "E": "ccc",
		},
		h12: false, hourFmt: "H时",
		rel: relSimple(map[string][4]string{
			"year": {"{0}年前", "{0}年前", "{0}年后", "{0}年后"}, "quarter": {"{0}个季度前", "{0}个季度前", "{0}个季度后", "{0}个季度后"},
			"month": {"{0}个月前", "{0}个月前", "{0}个月后", "{0}个月后"}, "week": {"{0}周前", "{0}周前", "{0}周后", "{0}周后"},
			"day": {"{0}天前", "{0}天前", "{0}天后", "{0}天后"}, "hour": {"{0}小时前", "{0}小时前", "{0}小时后", "{0}小时后"},
			"minute": {"{0}分钟前", "{0}分钟前", "{0}分钟后", "{0}分钟后"}, "second": {"{0}秒钟前", "{0}秒钟前", "{0}秒钟后", "{0}秒钟后"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "去年", 0: "今年", 1: "明年"}, "month": {-1: "上个月", 0: "本月", 1: "下个月"}, "week": {-1: "上周", 0: "本周", 1: "下周"},
			"day": {-2: "前天", -1: "昨天", 0: "今天", 1: "明天", 2: "后天"}, "second": {0: "现在"},
		},
		list: [3][3]string{{"、", "和", "和"}, {"、", "或", "或"}, {"", "", ""}},
	},
	"ko": {
		lang: "ko", dec: ".", grp: ",", minGrp: 1, pct: "{0}%", rangeSep: "~", cur: "¤{0}", curCode: "¤\u00a0{0}", acc: "(¤{0})", nu: "latn",
		compactShort: [12]string{"0천", "0만", "00만", "000만", "0000만", "0억", "00억", "000억", "0000억", "0조", "00조", "000조"},
		exp:          "E", infinity: "∞", nan: "NaN",
		months: intlNumMonthsCJK("월"),
		days: [3][7]string{
			{"일요일", "월요일", "화요일", "수요일", "목요일", "금요일", "토요일"},
			{"일", "월", "화", "수", "목", "금", "토"},
			{"일", "월", "화", "수", "목", "금", "토"},
		},
		ampm:    [2]string{"오전", "오후"},
		eras:    [3][2]string{{"BC", "AD"}, {"BC", "AD"}, {"기원전", "서기"}},
		dateFmt: [4]string{"y년 MMMM d일 EEEE", "y년 MMMM d일", "y. M. d.", "yy. M. d."},
		timeFmt: [4]string{"a h시 m분 s초 zzzz", "a h시 m분 s초 z", "a h:mm:ss", "a h:mm"},
		dtJoin:  [4]string{"{1} {0}", "{1} {0}", "{1} {0}", "{1} {0}"},
		skel: map[string]string{
			"yMd": "y. M. d.", "yMMMd": "y년 MMM d일", "yMMMMd": "y년 MMMM d일", "yMEd": "y. M. d. (EEE)", "yMMMEd": "y년 MMM d일 (EEE)", "yMMMMEd": "y년 MMMM d일 EEEE",
			"Md": "M. d.", "MMMd": "MMM d일", "MMMMd": "MMMM d일", "MEd": "M. d. (EEE)", "MMMEd": "MMM d일 (EEE)", "MMMMEd": "MMMM d일 EEEE",
			"yM": "y. M.", "yMMM": "y년 MMM", "yMMMM": "y년 MMMM", "y": "y년", "M": "M월", "MMM": "LLL", "MMMM": "LLLL", "d": "d일", "Ed": "d일 (EEE)", "E": "ccc",
		},
		h12: true, hourFmt: "a h시",
		rel: relSimple(map[string][4]string{
			"year": {"{0}년 전", "{0}년 전", "{0}년 후", "{0}년 후"}, "quarter": {"{0}분기 전", "{0}분기 전", "{0}분기 후", "{0}분기 후"},
			"month": {"{0}개월 전", "{0}개월 전", "{0}개월 후", "{0}개월 후"}, "week": {"{0}주 전", "{0}주 전", "{0}주 후", "{0}주 후"},
			"day": {"{0}일 전", "{0}일 전", "{0}일 후", "{0}일 후"}, "hour": {"{0}시간 전", "{0}시간 전", "{0}시간 후", "{0}시간 후"},
			"minute": {"{0}분 전", "{0}분 전", "{0}분 후", "{0}분 후"}, "second": {"{0}초 전", "{0}초 전", "{0}초 후", "{0}초 후"},
		}),
		relAuto: map[string]map[int]string{
			"year": {-1: "작년", 0: "올해", 1: "내년"}, "month": {-1: "지난달", 0: "이번 달", 1: "다음 달"}, "week": {-1: "지난주", 0: "이번 주", 1: "다음 주"},
			"day": {-2: "그저께", -1: "어제", 0: "오늘", 1: "내일", 2: "모레"}, "second": {0: "지금"},
		},
		list: [3][3]string{{", ", " 및 ", " 및 "}, {", ", " 또는 ", " 또는 "}, {" ", " ", " "}},
	},
	"ar": {
		lang: "ar", dec: ".", grp: ",", minGrp: 1, pct: "{0}\u200e%\u200e", cur: "\u200f{0}\u00a0¤", curCode: "\u200f{0}\u00a0¤", acc: "(\u061c{0}¤)", nu: "latn",
		signMark: "\u200e", curNeg: "\u200f-{0}\u00a0¤",
		compactShort: [12]string{"0\u00a0ألف", "00\u00a0ألف", "000\u00a0ألف", "0\u00a0مليون", "00\u00a0مليون", "000\u00a0مليون", "0\u00a0مليار", "00\u00a0مليار", "000\u00a0مليار", "0\u00a0ترليون", "00\u00a0ترليون", "000\u00a0ترليون"},
		exp:          "E", infinity: "∞", nan: "ليس\u00a0رقمًا",
		months: [3][12]string{
			{"يناير", "فبراير", "مارس", "أبريل", "مايو", "يونيو", "يوليو", "أغسطس", "سبتمبر", "أكتوبر", "نوفمبر", "ديسمبر"},
			{"يناير", "فبراير", "مارس", "أبريل", "مايو", "يونيو", "يوليو", "أغسطس", "سبتمبر", "أكتوبر", "نوفمبر", "ديسمبر"},
			{"ي", "ف", "م", "أ", "و", "ن", "ل", "غ", "س", "ك", "ب", "د"},
		},
		days: [3][7]string{
			{"الأحد", "الاثنين", "الثلاثاء", "الأربعاء", "الخميس", "الجمعة", "السبت"},
			{"الأحد", "الاثنين", "الثلاثاء", "الأربعاء", "الخميس", "الجمعة", "السبت"},
			{"ح", "ن", "ث", "ر", "خ", "ج", "س"},
		},
		ampm:    [2]string{"ص", "م"},
		eras:    [3][2]string{{"ق.م", "م"}, {"ق.م", "م"}, {"قبل الميلاد", "ميلادي"}},
		dateFmt: [4]string{"EEEE، d MMMM y", "d MMMM y", "dd\u200f/MM\u200f/y", "d\u200f/M\u200f/y"},
		timeFmt: [4]string{"h:mm:ss a zzzz", "h:mm:ss a z", "h:mm:ss a", "h:mm a"},
		dtJoin:  [4]string{"{1} في {0}", "{1} في {0}", "{1}، {0}", "{1}، {0}"},
		skel: map[string]string{
			"yMd": "d\u200f/M\u200f/y", "yMMMd": "d MMM y", "yMMMMd": "d MMMM y", "yMEd": "EEE، d\u200f/M\u200f/y", "yMMMEd": "EEE، d MMM y", "yMMMMEd": "EEEE، d MMMM y",
			"Md": "d\u200f/M", "MMMd": "d MMM", "MMMMd": "d MMMM", "MEd": "EEE، d\u200f/M", "MMMEd": "EEE، d MMM", "MMMMEd": "EEEE، d MMMM",
			"yM": "M\u200f/y", "yMMM": "MMM y", "yMMMM": "MMMM y", "y": "y", "M": "L", "MMM": "LLL", "MMMM": "LLLL", "d": "d", "Ed": "EEE، d", "E": "ccc",
		},
		h12: true, hourFmt: "h a",
		rel: map[string][2]map[string]string{
			"year":    {{"zero": "قبل {0} سنة", "one": "قبل سنة واحدة", "two": "قبل سنتين", "few": "قبل {0} سنوات", "many": "قبل {0} سنة", "other": "قبل {0} سنة"}, {"zero": "خلال {0} سنة", "one": "خلال سنة واحدة", "two": "خلال سنتين", "few": "خلال {0} سنوات", "many": "خلال {0} سنة", "other": "خلال {0} سنة"}},
			"month":   {{"zero": "قبل {0} شهر", "one": "قبل شهر واحد", "two": "قبل شهرين", "few": "قبل {0} أشهر", "many": "قبل {0} شهرًا", "other": "قبل {0} شهر"}, {"zero": "خلال {0} شهر", "one": "خلال شهر واحد", "two": "خلال شهرين", "few": "خلال {0} أشهر", "many": "خلال {0} شهرًا", "other": "خلال {0} شهر"}},
			"week":    {{"zero": "قبل {0} أسبوع", "one": "قبل أسبوع واحد", "two": "قبل أسبوعين", "few": "قبل {0} أسابيع", "many": "قبل {0} أسبوعًا", "other": "قبل {0} أسبوع"}, {"zero": "خلال {0} أسبوع", "one": "خلال أسبوع واحد", "two": "خلال أسبوعين", "few": "خلال {0} أسابيع", "many": "خلال {0} أسبوعًا", "other": "خلال {0} أسبوع"}},
			"day":     {{"zero": "قبل {0} يوم", "one": "قبل يوم واحد", "two": "قبل يومين", "few": "قبل {0} أيام", "many": "قبل {0} يومًا", "other": "قبل {0} يوم"}, {"zero": "خلال {0} يوم", "one": "خلال يوم واحد", "two": "خلال يومين", "few": "خلال {0} أيام", "many": "خلال {0} يومًا", "other": "خلال {0} يوم"}},
			"hour":    {{"zero": "قبل {0} ساعة", "one": "قبل ساعة واحدة", "two": "قبل ساعتين", "few": "قبل {0} ساعات", "many": "قبل {0} ساعة", "other": "قبل {0} ساعة"}, {"zero": "خلال {0} ساعة", "one": "خلال ساعة واحدة", "two": "خلال ساعتين", "few": "خلال {0} ساعات", "many": "خلال {0} ساعة", "other": "خلال {0} ساعة"}},
			"minute":  {{"zero": "قبل {0} دقيقة", "one": "قبل دقيقة واحدة", "two": "قبل دقيقتين", "few": "قبل {0} دقائق", "many": "قبل {0} دقيقة", "other": "قبل {0} دقيقة"}, {"zero": "خلال {0} دقيقة", "one": "خلال دقيقة واحدة", "two": "خلال دقيقتين", "few": "خلال {0} دقائق", "many": "خلال {0} دقيقة", "other": "خلال {0} دقيقة"}},
			"second":  {{"zero": "قبل {0} ثانية", "one": "قبل ثانية واحدة", "two": "قبل ثانيتين", "few": "قبل {0} ثوانٍ", "many": "قبل {0} ثانية", "other": "قبل {0} ثانية"}, {"zero": "خلال {0} ثانية", "one": "خلال ثانية واحدة", "two": "خلال ثانيتين", "few": "خلال {0} ثوانٍ", "many": "خلال {0} ثانية", "other": "خلال {0} ثانية"}},
			"quarter": {{"zero": "قبل {0} ربع سنة", "one": "قبل ربع سنة واحد", "two": "قبل ربعي سنة", "few": "قبل {0} أرباع سنة", "many": "قبل {0} ربع سنة", "other": "قبل {0} ربع سنة"}, {"zero": "خلال {0} ربع سنة", "one": "خلال ربع سنة واحد", "two": "خلال ربعي سنة", "few": "خلال {0} أرباع سنة", "many": "خلال {0} ربع سنة", "other": "خلال {0} ربع سنة"}},
		},
		relAuto: map[string]map[int]string{
			"year": {-1: "السنة الماضية", 0: "السنة الحالية", 1: "السنة القادمة"}, "month": {-1: "الشهر الماضي", 0: "هذا الشهر", 1: "الشهر القادم"},
			"week": {-1: "الأسبوع الماضي", 0: "هذا الأسبوع", 1: "الأسبوع القادم"}, "day": {-2: "أول أمس", -1: "أمس", 0: "اليوم", 1: "غدًا", 2: "بعد الغد"},
			"second": {0: "الآن"},
		},
		list: [3][3]string{{" و", " و", " و"}, {" أو ", " أو ", " أو "}, {" و", " و", " و"}},
	},
}

// intlRegional holds regional variants: a modified copy of the language data.
var intlRegional = map[string]func(l intlLocale) intlLocale{
	"en-GB": func(l intlLocale) intlLocale {
		l = intlEnGB(l)
		l.compactShort = [12]string{"0k", "00k", "000k", "0m", "00m", "000m", "0bn", "00bn", "000bn", "0tn", "00tn", "000tn"}
		return l
	},
}

func intlEnGB(l intlLocale) intlLocale {
	l.h12 = false
	l.dateFmt = [4]string{"EEEE d MMMM y", "d MMMM y", "d MMM y", "dd/MM/y"}
	l.timeFmt = [4]string{"HH:mm:ss zzzz", "HH:mm:ss z", "HH:mm:ss", "HH:mm"}
	l.skel = copySkel(l.skel, map[string]string{"yMd": "dd/MM/y", "yMMMd": "d MMM y", "yMMMMd": "d MMMM y", "yMEd": "EEE, dd/MM/y", "yMMMEd": "EEE d MMM y", "yMMMMEd": "EEEE d MMMM y",
		"Md": "dd/MM", "MMMd": "d MMM", "MMMMd": "d MMMM", "MEd": "EEE dd/MM", "MMMEd": "EEE d MMM", "MMMMEd": "EEEE d MMMM", "yM": "MM/y", "Ed": "EEE d"})
	l.ampm = [2]string{"am", "pm"}
	return l
}

var intlRegional2 = map[string]func(l intlLocale) intlLocale{
	"en-AU": func(l intlLocale) intlLocale {
		l = intlEnGB(l)
		l.exp = "e"
		l.h12 = true
		l.timeFmt = [4]string{"h:mm:ss a zzzz", "h:mm:ss a z", "h:mm:ss a", "h:mm a"}
		return l
	},
	"en-IN": func(l intlLocale) intlLocale {
		l = intlEnGB(l)
		l.grp2 = 2
		l.h12 = true
		l.timeFmt = [4]string{"h:mm:ss a zzzz", "h:mm:ss a z", "h:mm:ss a", "h:mm a"}
		return l
	},
	"en-CA": func(l intlLocale) intlLocale {
		l.skel = copySkel(l.skel, map[string]string{"yMd": "y-MM-dd", "Md": "MM-dd", "yM": "y-MM"})
		l.dateFmt[3] = "y-MM-dd"
		l.ampm = [2]string{"a.m.", "p.m."}
		return l
	},
	"fr-CA": func(l intlLocale) intlLocale {
		l.skel = copySkel(l.skel, map[string]string{"yMd": "y-MM-dd", "Md": "MM-dd", "yM": "y-MM"})
		l.dateFmt[3] = "y-MM-dd"
		l.grp = "\u00a0"
		l.timeFmt = [4]string{"HH 'h' mm 'min' ss 's' zzzz", "HH 'h' mm 'min' ss 's' z", "HH 'h' mm 'min' ss 's'", "HH 'h' mm"}
		return l
	},
	"de-CH": func(l intlLocale) intlLocale {
		l.grp, l.dec, l.pct = "'", ".", "{0}%"
		l.cur, l.curCode, l.curNeg, l.acc = "¤\u00a0{0}", "¤\u00a0{0}", "¤-{0}", "¤-{0}"
		return l
	},
	"de-AT": func(l intlLocale) intlLocale {
		l.grp, l.curGrp = "\u00a0", "."
		l.cur, l.curCode, l.acc = "¤\u00a0{0}", "¤\u00a0{0}", "-¤\u00a0{0}"
		return l
	},
	"fr-CH": func(l intlLocale) intlLocale { l.pct, l.curDec = "{0}%", "."; return l },
	"es-AR": func(l intlLocale) intlLocale {
		l = intlEs419(l)
		l.dec, l.grp = ",", "."
		l.cur, l.acc = "¤\u00a0{0}", "(¤\u00a0{0})"
		return l
	},
	"pt-PT": func(l intlLocale) intlLocale {
		l.grp = "\u00a0"
		l.minGrp = 2
		l.cur = "{0}\u00a0¤"
		l.curCode = "{0}\u00a0¤"
		l.acc = "({0}\u00a0¤)"
		l.rangeSep = " - "
		return l
	},
	"es-MX": func(l intlLocale) intlLocale {
		l.dec = "."
		l.grp = ","
		l.minGrp = 1
		l.cur = "¤{0}"
		l.curCode = "¤\u00a0{0}"
		l.pct = "{0}%"
		return l
	},
	"es-US": func(l intlLocale) intlLocale {
		l.dec = "."
		l.grp = ","
		l.minGrp = 1
		l.cur = "¤{0}"
		l.curCode = "¤\u00a0{0}"
		l.pct = "{0}%"
		l.h12 = true
		return l
	},
	"es-419": intlEs419,
	"zh-TW": func(l intlLocale) intlLocale {
		l.days[1] = [7]string{"週日", "週一", "週二", "週三", "週四", "週五", "週六"}
		l.compactShort = [12]string{"0", "0萬", "00萬", "000萬", "0000萬", "0億", "00億", "000億", "0000億", "0兆", "00兆", "000兆"}
		l.nan = "非數值"
		l.h12 = true
		l.timeFmt = [4]string{"Bh:mm:ss [zzzz]", "Bh:mm:ss [z]", "Bh:mm:ss", "Bh:mm"}
		return l
	},
	"ar-AE": func(l intlLocale) intlLocale { return l },
	"ar-MA": func(l intlLocale) intlLocale { l.dec = ","; l.grp = "."; return l },
	"ar-DZ": func(l intlLocale) intlLocale { l.dec = ","; l.grp = "."; return l },
	"ar-TN": func(l intlLocale) intlLocale { l.dec = ","; l.grp = "."; return l },
	"ar-LY": func(l intlLocale) intlLocale { l.dec = ","; l.grp = "."; return l },
}

func intlEs419(l intlLocale) intlLocale {
	l.dec, l.grp, l.minGrp = ".", ",", 1
	l.cur, l.curCode, l.pct = "¤{0}", "¤\u00a0{0}", "{0}%"
	return l
}

// intlArArab: Arabic regions whose default numbering system is still arab
// (ar itself defaults to latn since CLDR 42, as in Chromium).
func intlArArab(l intlLocale) intlLocale {
	l.nu, l.dec, l.grp = "arab", "٫", "٬"
	l.pct, l.pctSym, l.signMark, l.exp = "{0}%\u061c", "٪", "\u061c", "أس"
	l.acc, l.curNeg = "\u061c-{0}\u00a0¤", ""
	return l
}

func init() {
	for _, r := range []string{"BH", "DJ", "EG", "ER", "IL", "IQ", "JO", "KM", "KW", "LB", "MR", "OM", "PS", "QA", "SA", "SD", "SO", "SS", "SY", "TD", "YE"} {
		intlRegional2["ar-"+r] = intlArArab
	}
}

func copySkel(base map[string]string, over map[string]string) map[string]string {
	m := make(map[string]string, len(base))
	for k, v := range base {
		m[k] = v
	}
	for k, v := range over {
		m[k] = v
	}
	return m
}

// Currency data: minor digits (ISO 4217) and symbols.
var intlCurrencyDigits = map[string]int{
	"BHD": 3, "BIF": 0, "CLF": 4, "CLP": 0, "DJF": 0, "GNF": 0, "IQD": 3, "ISK": 0, "JOD": 3, "JPY": 0, "KMF": 0,
	"KRW": 0, "KWD": 3, "LYD": 3, "OMR": 3, "PYG": 0, "RWF": 0, "TND": 3, "UGX": 0, "UYI": 0, "UYW": 4, "VND": 0,
	"VUV": 0, "XAF": 0, "XOF": 0, "XPF": 0,
}

// symbol, narrow symbol (en); per-language overrides below.
var intlCurrencySymbols = map[string][2]string{
	"USD": {"$", "$"}, "EUR": {"€", "€"}, "GBP": {"£", "£"}, "JPY": {"¥", "¥"}, "CNY": {"CN¥", "¥"}, "KRW": {"₩", "₩"},
	"INR": {"₹", "₹"}, "RUB": {"RUB", "₽"}, "BRL": {"R$", "R$"}, "CAD": {"CA$", "$"}, "AUD": {"A$", "$"}, "MXN": {"MX$", "$"},
	"CHF": {"CHF", "CHF"}, "HKD": {"HK$", "$"}, "TWD": {"NT$", "$"}, "NZD": {"NZ$", "$"}, "ILS": {"₪", "₪"}, "VND": {"₫", "₫"},
	"PHP": {"₱", "₱"}, "XAF": {"FCFA", "FCFA"}, "XOF": {"F\u202fCFA", "F\u202fCFA"}, "THB": {"THB", "฿"}, "TRY": {"TRY", "₺"},
	"UAH": {"UAH", "₴"}, "PLN": {"PLN", "zł"}, "SEK": {"SEK", "kr"}, "NOK": {"NOK", "kr"}, "DKK": {"DKK", "kr"},
	"SGD": {"SGD", "$"}, "ZAR": {"ZAR", "R"}, "EGP": {"EGP", "E£"}, "SAR": {"SAR", "SAR"}, "AED": {"AED", "AED"},
	"NGN": {"NGN", "₦"}, "ARS": {"ARS", "$"}, "CLP": {"CLP", "$"}, "COP": {"COP", "$"}, "CZK": {"CZK", "Kč"}, "HUF": {"HUF", "Ft"},
	"IDR": {"IDR", "Rp"}, "MYR": {"MYR", "RM"}, "PKR": {"PKR", "Rs"}, "KZT": {"KZT", "₸"}, "GEL": {"GEL", "₾"}, "BTC": {"BTC", "BTC"},
}

// Currency symbols (symbol, narrow) by locale key (see ldata) where they differ
// from the language or from intlCurrencySymbols; generated from the symbols
// Chromium 156 (CLDR via ICU) reports through Intl.NumberFormat.
var intlCurrencySymbolsLoc = map[string]map[string][2]string{
	"en":     {"ISK": {"ISK", "kr"}, "RON": {"RON", "lei"}},
	"en-GB":  {"JPY": {"JP¥", "¥"}, "USD": {"US$", "$"}},
	"en-AU":  {"AUD": {"$", "$"}, "BRL": {"BRL", "R$"}, "CAD": {"CAD", "$"}, "CNY": {"CNY", "¥"}, "EGP": {"EGP", "£"}, "EUR": {"EUR", "€"}, "GBP": {"GBP", "£"}, "HKD": {"HKD", "$"}, "ILS": {"ILS", "₪"}, "INR": {"INR", "₹"}, "ISK": {"ISK", "Kr"}, "JPY": {"JPY", "¥"}, "KRW": {"KRW", "₩"}, "MXN": {"MXN", "$"}, "NZD": {"NZD", "$"}, "PHP": {"PHP", "₱"}, "SEK": {"SEK", "Kr"}, "TWD": {"TWD", "$"}, "USD": {"USD", "$"}, "VND": {"VND", "₫"}, "XAF": {"XAF", "XAF"}, "XOF": {"XOF", "XOF"}},
	"en-IN":  {"JPY": {"JP¥", "¥"}},
	"en-CA":  {"CAD": {"$", "$"}, "JPY": {"JP¥", "¥"}, "USD": {"US$", "$"}},
	"fr":     {"ARS": {"$AR", "$"}, "AUD": {"$AU", "$"}, "CAD": {"$CA", "$"}, "CLP": {"$CL", "$"}, "CNY": {"CNY", "¥"}, "COP": {"$CO", "$"}, "EGP": {"EGP", "£E"}, "GBP": {"£GB", "£"}, "HKD": {"HKD", "$"}, "ISK": {"ISK", "kr"}, "JPY": {"JPY", "¥"}, "MXN": {"$MX", "$"}, "NZD": {"$NZ", "$"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "L"}, "SGD": {"$SG", "$"}, "TWD": {"TWD", "NT$"}, "USD": {"$US", "$"}},
	"fr-CA":  {"ARS": {"ARS", "$"}, "AUD": {"$\u00a0AU", "$"}, "CAD": {"$", "$"}, "CLP": {"CLP", "$"}, "CNY": {"CN¥", "¥"}, "COP": {"COP", "$"}, "GBP": {"£", "£"}, "HKD": {"$\u00a0HK", "$"}, "ILS": {"ILS", "₪"}, "INR": {"INR", "₹"}, "JPY": {"¥", "¥"}, "KRW": {"KRW", "₩"}, "MXN": {"MXN", "$"}, "NZD": {"$\u00a0NZ", "$"}, "SGD": {"$\u00a0SG", "$"}, "USD": {"$\u00a0US", "$"}, "VND": {"VND", "₫"}, "XAF": {"XAF", "XAF"}, "XOF": {"XOF", "XOF"}},
	"de":     {"AUD": {"AU$", "$"}, "ISK": {"ISK", "kr"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "L"}, "THB": {"฿", "฿"}, "TWD": {"NT$", "NT$"}},
	"de-CH":  {"EUR": {"EUR", "EUR"}},
	"es":     {"AUD": {"AUD", "$"}, "BRL": {"BRL", "R$"}, "CAD": {"CAD", "$"}, "CNY": {"CNY", "¥"}, "EGP": {"EGP", "EGP"}, "GBP": {"GBP", "£"}, "HKD": {"HKD", "$"}, "ILS": {"ILS", "₪"}, "INR": {"INR", "₹"}, "ISK": {"ISK", "kr"}, "JPY": {"JPY", "¥"}, "KRW": {"KRW", "₩"}, "MXN": {"MXN", "$"}, "NZD": {"NZD", "$"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "L"}, "THB": {"฿", "฿"}, "TWD": {"TWD", "NT$"}, "USD": {"US$", "$"}, "XAF": {"XAF", "XAF"}, "XOF": {"XOF", "XOF"}},
	"es-MX":  {"EGP": {"EGP", "E£"}, "EUR": {"EUR", "€"}, "MXN": {"$", "$"}, "RON": {"RON", "lei"}, "THB": {"THB", "฿"}, "USD": {"USD", "$"}, "VND": {"VND", "₫"}},
	"es-US":  {"EGP": {"EGP", "E£"}, "EUR": {"EUR", "€"}, "JPY": {"¥", "¥"}, "RON": {"RON", "lei"}, "THB": {"THB", "฿"}, "USD": {"$", "$"}, "VND": {"VND", "₫"}},
	"es-419": {"EGP": {"EGP", "E£"}, "EUR": {"EUR", "€"}, "THB": {"THB", "฿"}, "USD": {"USD", "$"}, "VND": {"VND", "₫"}},
	"es-AR":  {"ARS": {"$", "$"}, "EGP": {"EGP", "E£"}, "EUR": {"EUR", "€"}, "THB": {"THB", "฿"}, "VND": {"VND", "₫"}},
	"it":     {"BRL": {"BRL", "R$"}, "EGP": {"EGP", "£E"}, "HKD": {"HKD", "$"}, "INR": {"INR", "₹"}, "ISK": {"ISK", "kr"}, "JPY": {"JPY", "¥"}, "KRW": {"KRW", "₩"}, "MXN": {"MXN", "$"}, "NOK": {"NOK", "NKr"}, "RON": {"RON", "lei"}, "THB": {"฿", "฿"}, "TWD": {"TWD", "NT$"}, "USD": {"USD", "$"}, "VND": {"VND", "₫"}},
	"pt":     {"AUD": {"AU$", "$"}, "ISK": {"ISK", "kr"}, "JPY": {"JP¥", "¥"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "L"}, "THB": {"฿", "฿"}, "TWD": {"NT$", "NT$"}, "USD": {"US$", "$"}},
	"nl":     {"AUD": {"AU$", "$"}, "CAD": {"C$", "$"}, "ISK": {"ISK", "kr"}, "JPY": {"JP¥", "¥"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "lei"}, "THB": {"฿", "฿"}, "TWD": {"NT$", "NT$"}, "USD": {"US$", "$"}},
	"ja":     {"CNY": {"元", "￥"}, "ISK": {"ISK", "kr"}, "JPY": {"￥", "￥"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "レイ"}},
	"zh":     {"AUD": {"AU$", "$"}, "CNY": {"¥", "¥"}, "ISK": {"ISK", "kr"}, "JPY": {"JP¥", "¥"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "lei"}, "TWD": {"NT$", "NT$"}, "USD": {"US$", "$"}},
	"zh-TW":  {"CNY": {"CN¥", "¥"}, "JPY": {"¥", "¥"}, "KRW": {"￦", "₩"}, "RON": {"RON", "L"}, "TWD": {"$", "$"}},
	"ko":     {"AUD": {"AU$", "$"}, "ISK": {"ISK", "kr"}, "JPY": {"JP¥", "¥"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "L"}, "TWD": {"NT$", "NT$"}, "USD": {"US$", "$"}},
	"ru":     {"ISK": {"ISK", "kr"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "L"}, "RUB": {"₽", "₽"}, "THB": {"฿", "฿"}, "TWD": {"NT$", "NT$"}, "UAH": {"грн.", "₴"}},
	"ar":     {"AED": {"د.إ.", "د.إ."}, "ARS": {"ARS", "AR$"}, "AUD": {"AU$", "AU$"}, "CAD": {"CA$", "CA$"}, "CLP": {"CLP", "CL$"}, "CNY": {"CN¥", "CN¥"}, "COP": {"COP", "CO$"}, "EGP": {"ج.م.", "E£"}, "GBP": {"UK£", "UK£"}, "HKD": {"HK$", "HK$"}, "ISK": {"ISK", "kr"}, "JPY": {"JP¥", "JP¥"}, "MAD": {"د.م.", "د.م."}, "MXN": {"MX$", "MX$"}, "NZD": {"NZ$", "NZ$"}, "PHP": {"PHP", "₱"}, "RON": {"RON", "lei"}, "SAR": {"ر.س.", "ر.س."}, "THB": {"฿", "฿"}, "TWD": {"NT$", "NT$"}, "USD": {"US$", "US$"}},
}

var intlCurrencyNamesEn = map[string][2]string{
	"USD": {"US dollar", "US dollars"}, "EUR": {"euro", "euros"}, "GBP": {"British pound", "British pounds"},
	"JPY": {"Japanese yen", "Japanese yen"}, "CNY": {"Chinese yuan", "Chinese yuan"}, "KRW": {"South Korean won", "South Korean won"},
	"INR": {"Indian rupee", "Indian rupees"}, "RUB": {"Russian ruble", "Russian rubles"}, "BRL": {"Brazilian real", "Brazilian reals"},
	"CAD": {"Canadian dollar", "Canadian dollars"}, "AUD": {"Australian dollar", "Australian dollars"}, "MXN": {"Mexican peso", "Mexican pesos"},
	"CHF": {"Swiss franc", "Swiss francs"}, "HKD": {"Hong Kong dollar", "Hong Kong dollars"}, "SEK": {"Swedish krona", "Swedish kronor"},
	"NOK": {"Norwegian krone", "Norwegian kroner"}, "DKK": {"Danish krone", "Danish kroner"}, "PLN": {"Polish zloty", "Polish zlotys"},
	"TRY": {"Turkish lira", "Turkish Lira"}, "ZAR": {"South African rand", "South African rand"}, "SGD": {"Singapore dollar", "Singapore dollars"},
	"NZD": {"New Zealand dollar", "New Zealand dollars"}, "TWD": {"New Taiwan dollar", "New Taiwan dollars"}, "ILS": {"Israeli new shekel", "Israeli new shekels"},
	"THB": {"Thai baht", "Thai baht"}, "UAH": {"Ukrainian hryvnia", "Ukrainian hryvnias"}, "BTC": {"Bitcoin", "Bitcoins"},
}

// Units (sanctioned simple units): short, narrow, long singular, long plural (en).
var intlUnits = map[string][4]string{
	"acre": {"ac", "ac", "acre", "acres"}, "bit": {"bit", "bit", "bit", "bits"}, "byte": {"byte", "B", "byte", "bytes"},
	"celsius": {"°C", "°C", "degree Celsius", "degrees Celsius"}, "centimeter": {"cm", "cm", "centimeter", "centimeters"},
	"day": {"day", "d", "day", "days"}, "degree": {"deg", "°", "degree", "degrees"}, "fahrenheit": {"°F", "°", "degree Fahrenheit", "degrees Fahrenheit"},
	"fluid-ounce": {"fl oz", "fl oz", "fluid ounce", "fluid ounces"}, "foot": {"ft", "′", "foot", "feet"}, "gallon": {"gal", "gal", "gallon", "gallons"},
	"gigabit": {"Gb", "Gb", "gigabit", "gigabits"}, "gigabyte": {"GB", "GB", "gigabyte", "gigabytes"}, "gram": {"g", "g", "gram", "grams"},
	"hectare": {"ha", "ha", "hectare", "hectares"}, "hour": {"hr", "h", "hour", "hours"}, "inch": {"in", "″", "inch", "inches"},
	"kilobit": {"kb", "kb", "kilobit", "kilobits"}, "kilobyte": {"kB", "kB", "kilobyte", "kilobytes"}, "kilogram": {"kg", "kg", "kilogram", "kilograms"},
	"kilometer": {"km", "km", "kilometer", "kilometers"}, "liter": {"L", "L", "liter", "liters"}, "megabit": {"Mb", "Mb", "megabit", "megabits"},
	"megabyte": {"MB", "MB", "megabyte", "megabytes"}, "meter": {"m", "m", "meter", "meters"}, "microsecond": {"μs", "μs", "microsecond", "microseconds"},
	"mile": {"mi", "mi", "mile", "miles"}, "mile-scandinavian": {"smi", "smi", "mile-scandinavian", "miles-scandinavian"},
	"milliliter": {"mL", "mL", "milliliter", "milliliters"}, "millimeter": {"mm", "mm", "millimeter", "millimeters"},
	"millisecond": {"ms", "ms", "millisecond", "milliseconds"}, "minute": {"min", "m", "minute", "minutes"}, "month": {"mth", "m", "month", "months"},
	"nanosecond": {"ns", "ns", "nanosecond", "nanoseconds"}, "ounce": {"oz", "oz", "ounce", "ounces"}, "percent": {"%", "%", "percent", "percent"},
	"petabyte": {"PB", "PB", "petabyte", "petabytes"}, "pound": {"lb", "lb", "pound", "pounds"}, "second": {"sec", "s", "second", "seconds"},
	"stone": {"st", "st", "stone", "stones"}, "terabit": {"Tb", "Tb", "terabit", "terabits"}, "terabyte": {"TB", "TB", "terabyte", "terabytes"},
	"week": {"wk", "w", "week", "weeks"}, "yard": {"yd", "yd", "yard", "yards"}, "year": {"yr", "y", "year", "years"},
}

// Digits of the numbering systems Intl supports.
var intlNumberingSystems = map[string]string{
	"arab": "٠١٢٣٤٥٦٧٨٩", "arabext": "۰۱۲۳۴۵۶۷۸۹", "beng": "০১২৩৪৫৬৭৮৯", "deva": "०१२३४५६७८९", "fullwide": "０１２３４５６７８９",
	"hanidec": "〇一二三四五六七八九", "khmr": "០១២៣៤៥៦៧៨៩", "latn": "0123456789", "mymr": "၀၁၂၃၄၅၆၇၈၉", "thai": "๐๑๒๓๔๕๖๗๘๙",
	"tibt": "༠༡༢༣༤༥༦༧༨༩", "telu": "౦౧౨౩౪౫౬౭౮౯", "tamldec": "௦௧௨௩௪௫௬௭௮௯", "gujr": "૦૧૨૩૪૫૬૭૮૯", "guru": "੦੧੨੩੪੫੬੭੮੯",
	"knda": "೦೧೨೩೪೫೬೭೮೯", "laoo": "໐໑໒໓໔໕໖໗໘໙", "mlym": "൦൧൨൩൪൫൬൭൮൯", "orya": "୦୧୨୩୪୫୬୭୮୯",
}
