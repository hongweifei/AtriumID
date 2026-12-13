package main

import "regexp"

const (
	brandMappingVersion            = "2026-12-13-mas-1.31.0"
	replacementOrganizationAccount = "组织账号"
	replacementServerAddress       = "服务地址"
)

// literalReplacement is applied before word replacements. An empty Replace
// means the configured brand name.
type literalReplacement struct {
	Find    string
	Replace string
}

// wordReplacement uses the same regular expression syntax in Go and in the
// browser script. ExcludeTrailingDot keeps host names such as Matrix.org
// intact even though they start with a visible brand word.
type wordReplacement struct {
	Pattern            string
	Replace            string
	ExcludeTrailingDot bool
}

var brandLiteralReplacements = []literalReplacement{
	{Find: "Matrix Authentication Service"},
	{Find: "Matrix ID", Replace: replacementOrganizationAccount},
}

var brandWordReplacements = []wordReplacement{
	{Pattern: `\bMatrix\b`, ExcludeTrailingDot: true},
	{Pattern: `\bHomeserver\b`, Replace: replacementServerAddress},
	{Pattern: `\bhomeserver\b`, Replace: replacementServerAddress},
	{Pattern: `\bHome [Ss]erver\b`, Replace: replacementServerAddress},
}

type compiledWordReplacement struct {
	re                 *regexp.Regexp
	replace            string
	excludeTrailingDot bool
}

var compiledWordReplacements = func() []compiledWordReplacement {
	result := make([]compiledWordReplacement, 0, len(brandWordReplacements))
	for _, item := range brandWordReplacements {
		result = append(result, compiledWordReplacement{
			re:                 regexp.MustCompile(item.Pattern),
			replace:            item.Replace,
			excludeTrailingDot: item.ExcludeTrailingDot,
		})
	}
	return result
}()
