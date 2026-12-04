// Package quick answers a short, fixed list of everyday questions about
// this computer without a language model and without the network: the
// time, the date, the day of the week, the time zone, the battery, how
// long the computer has been on, free disk space, the network, the
// system's version, and the processor and memory. Each answer is
// read-only and comes with a short spoken form.
//
// The scope is strict on purpose. A request is matched against a fixed
// set of phrasings in English and Brazilian Portuguese, as a whole (a few
// polite words around it are allowed, nothing else): "what time is it"
// matches, "what time is it in Tokyo" or "what time does the shop close"
// do not. Anything that does not match is not this package's business and
// keeps its current path (the desktop's rules, the system assistant's
// translator). There is no arithmetic and no general knowledge here.
//
// `basalt answer` exposes it to the desktop shell (the command bar and
// voice both end in the shell's Ask, which asks it first) and `basalt
// ask` tries it before its translator; docs/assistant.md has the
// interface.
package quick

import (
	"regexp"
	"strings"
	"unicode"
)

// Intents.
const (
	Time     = "time"
	Date     = "date"
	Weekday  = "weekday"
	TimeZone = "timezone"
	Battery  = "battery"
	Uptime   = "uptime"
	DiskFree = "disk_free"
	Network  = "network"
	Version  = "os_version"
	Hardware = "hardware" // processor and memory
)

// Intents lists every intent, in a stable order.
var Intents = []string{Time, Date, Weekday, TimeZone, Battery, Uptime, DiskFree, Network, Version, Hardware}

// The phrasings, after Normalize (lower case, no accents, no
// punctuation, "what's" written "whats"). Each pattern must match the
// whole request once the polite words around it are gone.
var patterns = map[string][]string{
	Time: {
		// English
		`what(s| is) the (current |exact )?time( now| right now)?`,
		`what time is it( now| right now)?`,
		`what time it is( now| right now)?`,
		`(the )?(current |exact )?time( now| right now)?`,
		`what time do (we|i) have`,
		// Portuguese
		`que horas? (sao|e|seria)( agora)?`,
		`(sao|e) que horas?( agora)?`,
		`qual (e |eh )?(a )?hora( certa| atual| exata)?( agora)?`,
		`(a )?hora( certa| atual| exata)?( agora)?`,
		`(as )?horas( agora)?`,
		`(voce )?(tem|teria) (as )?horas?`,
	},
	Date: {
		`what(s| is) (the )?(date|todays date)( today)?`,
		`what date is (it|today)( today)?`,
		`(the |todays )?date( today)?`,
		`(what(s| is) )?today`,
		`que dia (e|eh) hoje`,
		`hoje (e|eh) que dia( do mes)?`,
		`que dia (do mes )?(e|eh) hoje`,
		`qual (e |eh )?(a )?data( de hoje| atual)?`,
		`que data (e|eh) hoje`,
		`(a )?data( de hoje| atual)?`,
		`(o )?dia de hoje`,
	},
	Weekday: {
		`what day (of the week )?is (it|today)( today)?`,
		`which day of the week is (it|today)( today)?`,
		`what(s| is) the day( of the week)?( today)?`,
		`(the )?day of the week`,
		`que dia da semana (e|eh) hoje`,
		`hoje (e|eh) que dia da semana`,
		`qual (e |eh )?o dia da semana( de hoje)?`,
		`(o )?dia da semana( de hoje)?`,
	},
	TimeZone: {
		`what(s| is) (my |the |this computers |the current )?time ?zone`,
		`which time ?zone (am i in|is this|is set|do i have|are we in)`,
		`what time ?zone (am i in|is this|is set|do i have|are we in)`,
		`(my |the |current )?time ?zone`,
		`qual (e |eh )?(o )?(meu )?fuso( horario)?( atual| do computador| configurado)?`,
		`que fuso( horario)? (e esse|e este|estou|eu estou|esta configurado|o computador usa)`,
		`(o )?(meu )?fuso horario( atual)?`,
	},
	Battery: {
		`(the )?battery( level| status| charge| percentage)?`,
		`how much battery( do i have left| do i have| is left| left| remains| remaining)?`,
		`how(s| is) (the|my) battery( doing)?`,
		`what(s| is) (the|my) battery( level| status| charge| percentage| at)?`,
		`is (the|my) battery charging`,
		`is (it|the computer|the laptop) charging`,
		`am i (charging|on battery)`,
		`(a )?bateria`,
		`(o )?nivel da bateria`,
		`quanto (de |tem de |resta de |sobra de )?bateria( tem| resta| sobra| eu tenho)?`,
		`quanta bateria( tem| resta| sobra| eu tenho)?`,
		`como (esta|ta) a bateria`,
		`qual (e |eh )?(o )?(nivel|estado|status|carga|porcentagem) da bateria`,
		`(a bateria|o notebook|o computador) (esta|ta) carregando`,
		`(esta|ta) carregando`,
		`(a )?carga da bateria`,
	},
	Uptime: {
		`uptime`,
		`how long (has|have) (the |this |my )?(computer|system|machine|laptop|pc|it) been (up|on|running)( for)?`,
		`how long (since|ago) (the |my )?(last )?(boot|reboot|restart|start)`,
		`when (did|was) (the |this |my )?(computer|system|machine|laptop|pc) (start|started|boot|booted|turned on)( up)?`,
		`(ha )?quanto tempo (o |a )?(computador|sistema|maquina|notebook|pc) (esta|ta) ligad(o|a)`,
		`(o |a )?(computador|sistema|maquina|notebook|pc) (esta|ta) ligad(o|a) (ha|faz) quanto tempo`,
		`quando (o |a )?(computador|sistema|maquina|notebook|pc) foi ligad(o|a)`,
		`(o )?tempo ligado`,
		`(ha )?quanto tempo desde (o |a )?(ultimo |ultima )?(boot|reinicio|inicializacao)`,
	},
	DiskFree: {
		`(how much )?free (disk )?space( on (the|my) disk| left| is there| do i have)?`,
		`how much (disk |storage )?space (is left|is free|do i have( left)?|remains|is there)`,
		`how much space (is )?left( on (the|my) disk)?`,
		`(free|available) (disk|storage)( space)?`,
		`(o )?espaco (livre|disponivel)( no disco| em disco)?`,
		`quanto (de )?espaco (livre|disponivel)( tem| eu tenho| resta| sobra)?( no disco| em disco)?`,
		`quanto (de )?espaco (tem|resta|sobra|eu tenho)( livre)?( no disco| em disco)?`,
		`quanto (tem|resta|sobra) (de espaco )?(livre )?(no disco|em disco)`,
	},
	Network: {
		`am i (online|connected)( to the internet| to the network)?`,
		`(do i have|is there) (an )?internet( connection)?`,
		`is (the )?(internet|network|wi ?fi) (on|up|working|connected)`,
		`what (wi ?fi|network)( am i on| am i connected to| is this| is connected)`,
		`which (wi ?fi|network)( am i on| am i connected to| is this| is connected)`,
		`what(s| is) (the|my) (wi ?fi|network)( name)?`,
		`(the )?(wi ?fi|network)( name| status)`,
		`(estou|to|eu estou) (conectado|online)( na internet| a internet| na rede)?`,
		`(tem|tenho|ha) internet`,
		`(a )?internet (esta|ta) funcionando`,
		`qual (e |eh )?(a |o )?(rede wi ?fi|rede|wi ?fi)( que (eu )?(estou|to) (conectado|conectada|usando))?`,
		`qual (e |eh )?o nome (da rede|do wi ?fi)`,
		`(em )?que (rede|wi ?fi) (eu )?(estou|to)( conectado)?`,
		`(o )?nome (da rede|do wi ?fi)`,
		`(o )?status da (rede|internet|conexao)`,
	},
	Version: {
		`what (os |system |basalt )?version (is this|am i running|do i have|is installed)`,
		`what version of (basalt|basalt os|the system) (is this|am i running|do i have|is installed)`,
		`which version of (basalt|basalt os|the system)( is this| am i running| do i have| is installed)?`,
		`(the |my )?(os |system |basalt |basalt os )?version`,
		`what(s| is) (the |my )?(os|system|basalt|basalt os) version`,
		`qual (e |eh )?(a )?versao (do sistema|do basalt|do basalt os|instalada)`,
		`(a )?versao (do sistema|do basalt|do basalt os)`,
		`que versao (do sistema |do basalt |do basalt os )?(e essa|e esta|estou usando|eu tenho|esta instalada)`,
		`que sistema (e esse|e este|estou usando)`,
	},
	Hardware: {
		`how much (memory|ram)( do i have| is free| is used| is in use| is left| is available)?`,
		`(the )?(memory|ram)( usage| use| status)?`,
		`what(s| is) (the |my )?(memory|ram)( usage| use)?`,
		`what (cpu|processor) (do i have|is this|does this computer have)`,
		`what(s| is) (the |my )?(cpu|processor)`,
		`(the |my )?(cpu|processor)`,
		`(the )?(cpu|processor) and memory`,
		`quanta (memoria|ram)( eu tenho| tem| livre| esta livre| em uso| esta em uso| sobra| resta)?`,
		`(a )?(memoria|ram)( ram)?( livre| em uso)?`,
		`(o )?uso de (memoria|ram)`,
		`qual (e |eh )?(o )?(processador|cpu)( do computador| desse computador| deste computador)?`,
		`que processador (e esse|e este|eu tenho|tem|o computador tem)`,
		`(o )?(processador|cpu)`,
		`(o )?(processador|cpu) e (a )?memoria`,
	},
}

// fillers are polite words around a request, removed from its start
// (prefixes) and its end (suffixes) before it is matched. They carry no
// meaning of their own.
var (
	prefixes = []string{
		"hey basalt", "hi basalt", "ok basalt", "basalt", "hey", "ok", "okay", "hi", "please",
		"can you tell me", "could you tell me", "would you tell me", "can you say", "do you know", "tell me", "say", "i want to know", "let me know",
		"oi basalt", "ola basalt", "e ai basalt", "oi", "ola", "e ai", "por favor", "por gentileza",
		"voce pode me dizer", "voce poderia me dizer", "pode me dizer", "poderia me dizer", "sabe me dizer", "voce sabe me dizer",
		"voce sabe", "sabe", "me diz", "me diga", "me fala", "me fale", "me informa", "me informe", "diz", "diga", "fala", "fale", "quero saber", "eu quero saber",
	}
	suffixes = []string{"please", "for me", "por favor", "pra mim", "para mim", "ai", "por gentileza"}
)

var compiled = func() map[string]*regexp.Regexp {
	out := map[string]*regexp.Regexp{}
	for intent, ps := range patterns {
		out[intent] = regexp.MustCompile(`^(` + strings.Join(ps, `|`) + `)$`)
	}
	return out
}()

// Normalize lowers a request, takes the accents off its letters (so "são",
// "sao" and "SÃO" are the same word), writes "what's" as "whats" and
// turns every other character that is not a letter or a digit into a
// blank, then joins the words with single blanks.
func Normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r == '\'' || r == '’' {
			continue
		}
		if f, ok := fold[r]; ok {
			r = f
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

var fold = map[rune]rune{
	'á': 'a', 'à': 'a', 'â': 'a', 'ã': 'a', 'ä': 'a', 'é': 'e', 'ê': 'e', 'è': 'e', 'ë': 'e', 'í': 'i', 'ì': 'i', 'î': 'i', 'ï': 'i',
	'ó': 'o', 'ò': 'o', 'ô': 'o', 'õ': 'o', 'ö': 'o', 'ú': 'u', 'ù': 'u', 'û': 'u', 'ü': 'u', 'ç': 'c', 'ñ': 'n',
}

// trim removes the polite words around a normalized request, longest
// first, repeatedly ("hey basalt, can you tell me ... please").
func trim(s string) string {
	for changed := true; changed; {
		changed = false
		for _, p := range prefixes {
			if s == p {
				break
			}
			if strings.HasPrefix(s, p+" ") {
				s, changed = s[len(p)+1:], true
			}
		}
		for _, p := range suffixes {
			if strings.HasSuffix(s, " "+p) {
				s, changed = s[:len(s)-len(p)-1], true
			}
		}
	}
	return s
}

// Match returns the intent of a request, if it is one of the fixed
// questions. A request of more than 120 characters is never one.
func Match(text string) (string, bool) {
	if len(text) > 120 {
		return "", false
	}
	s := trim(Normalize(text))
	if s == "" {
		return "", false
	}
	for _, intent := range Intents {
		if compiled[intent].MatchString(s) {
			return intent, true
		}
	}
	return "", false
}
