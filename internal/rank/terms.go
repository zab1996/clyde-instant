package rank

import (
	"regexp"
	"strings"
)

// Word lists filter_results checks release names against.

var adultTerms = []string{
	"xxx", "porn", "hentai", "brazzers", "playboy", "penthouse",
	"bangbros", "naughtyamerica", "blacked", "tushy", "vixen", "pornhub",
	"xvideos", "xhamster", "redtube", "youporn", "eporner", "xnxx", "spankbang",
	"pornhd", "xmovies", "beeg", "porntrex", "chaturbate", "myfreecams",
	"cam4", "camsoda", "livejasmin", "streamate", "stripchat", "bongacams",
	"adultfriendfinder", "fling", "ashleymadison", "seekingarrangement",
	"onlyfans", "manyvids", "clips4sale", "pornhubpremium", "brazzersnetwork",
	"realitykings", "mofos", "digitalplayground", "twistys", "evilangel", "kink",
	"gfrevenge", "puba", "fakehub", "naughtyamerica", "teamskeet", "bangbros",
	"blacked", "blackedraw", "tushy", "tushyraw", "vixen", "sweetsinner",
	"sweetheartvideo", "girlsway", "whiteghetto", "devilsfilm", "peternorth",
	"roccocontent", "julesjordan", "manuelferrara", "legalpornonetwork", "vivid",
	"wickedpictures", "hustler", "penthouse", "playboy", "playboyplus", "adulttime",
	"brazzers", "realitykings", "mofos", "digitalplayground", "fakehub",
}

var adultRe = regexp.MustCompile(`(?i)` + strings.Join(adultTerms, "|"))

var f1RaceTerms = []string{
	"race", "grand prix", "round", "fp", "qualifying", "sprint", "testing",
	"pre-race", "post-race", "pre-qualifying", "post-qualifying", "pre-sprint", "post-sprint",
	"weekend warm-up", "drivers press conference", "jolyon palmers analysis",
	"australian grand prix", "chinese grand prix", "japanese grand prix", "bahrain grand prix",
	"saudi arabian grand prix", "emilia romagna grand prix", "monaco grand prix", "spanish grand prix",
	"british grand prix", "belgian grand prix", "hungarian grand prix", "miami grand prix",
	"austrian grand prix", "dutch grand prix", "italian grand prix", "azerbaijan grand prix",
	"singapore grand prix", "united states grand prix", "mexico grand prix", "sao paulo grand prix",
	"las vegas grand prix", "qatar grand prix", "abu dhabi grand prix",
}
