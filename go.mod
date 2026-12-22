module github.com/gocolly/colly/v2

go 1.26.0

require (
	github.com/PuerkitoBio/goquery v1.14.0
	github.com/antchfx/htmlquery v1.4.0
	github.com/antchfx/xmlquery v1.6.0
	github.com/gobwas/glob v1.1.0
	github.com/jawher/mow.cli v1.2.0
	github.com/kennygrant/sanitize v1.2.4
	github.com/nlnwa/whatwg-url v0.6.2
	github.com/saintfish/chardet v0.0.0-20230101081208-5e3ef4b5456d
	github.com/temoto/robotstxt v1.1.2
	golang.org/x/net v0.65.0
	google.golang.org/appengine v1.6.8
)

// The repository was moved to github.com/NationalLibraryOfNorway/whatwg-url, but the import path is still github.com/nlnwa/whatwg-url.
replace github.com/nlnwa/whatwg-url => github.com/NationalLibraryOfNorway/whatwg-url v0.6.2

require (
	github.com/andybalholm/cascadia v1.3.5 // indirect
	github.com/antchfx/xpath v1.4.1 // indirect
	github.com/bits-and-blooms/bitset v1.20.0 // indirect
	github.com/golang/groupcache v0.0.0-20241129210726-2c02b8208cf8 // indirect
	github.com/golang/protobuf v1.5.4 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
