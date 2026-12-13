package coding

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

func TestZZZScratchFrontmatterDifferential(t *testing.T) {
	data, err := os.ReadFile("/tmp/fm/cases.json")
	if err != nil {
		t.Skip(err)
	}
	var cases []struct {
		Block  string `json:"block"`
		Body   string `json:"body"`
		Result struct {
			OK          bool    `json:"ok"`
			Error       *string `json:"error"`
			Body        *string `json:"body"`
			Name        *string `json:"name"`
			Description *string `json:"description"`
			Disable     bool    `json:"disable"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	var problems []string
	for index, c := range cases {
		content := "---\n" + c.Block + "---\n" + c.Body
		parsed := ParseFrontmatter(content)
		if !c.Result.OK {
			if parsed.Err == "" {
				problems = append(problems, "case "+strconv.Itoa(index)+" "+strconv.Quote(c.Block)+": yaml threw ("+*c.Result.Error+") but the port accepted it")
			}
			continue
		}
		if parsed.Err != "" {
			problems = append(problems, "case "+strconv.Itoa(index)+" "+strconv.Quote(c.Block)+": port errored "+strconv.Quote(parsed.Err)+" where yaml parsed")
			continue
		}
		if parsed.Body != *c.Result.Body {
			problems = append(problems, "case "+strconv.Itoa(index)+" body: want "+strconv.Quote(*c.Result.Body)+" got "+strconv.Quote(parsed.Body))
		}
		gotName := parsed.Frontmatter["name"]
		if parsed.NonStrings["name"] {
			gotName = ""
			if c.Result.Name != nil {
				problems = append(problems, "case "+strconv.Itoa(index)+" "+strconv.Quote(c.Block)+": name non-string in port, string "+strconv.Quote(*c.Result.Name)+" in yaml")
			}
		}
		if c.Result.Name != nil && gotName != *c.Result.Name {
			problems = append(problems, "case "+strconv.Itoa(index)+" "+strconv.Quote(c.Block)+": name want "+strconv.Quote(*c.Result.Name)+" got "+strconv.Quote(gotName))
		}
		gotDescription := parsed.Frontmatter["description"]
		if parsed.NonStrings["description"] {
			gotDescription = ""
			if c.Result.Description != nil {
				problems = append(problems, "case "+strconv.Itoa(index)+" "+strconv.Quote(c.Block)+": description non-string in port, string "+strconv.Quote(*c.Result.Description)+" in yaml")
			}
		}
		if c.Result.Description != nil && gotDescription != *c.Result.Description {
			problems = append(problems, "case "+strconv.Itoa(index)+" "+strconv.Quote(c.Block)+": description want "+strconv.Quote(*c.Result.Description)+" got "+strconv.Quote(gotDescription))
		}
		if parsed.Booleans["disable-model-invocation"] != c.Result.Disable {
			problems = append(problems, "case "+strconv.Itoa(index)+" "+strconv.Quote(c.Block)+": disable want "+strconv.FormatBool(c.Result.Disable)+" got "+strconv.FormatBool(parsed.Booleans["disable-model-invocation"]))
		}
	}
	for i, problem := range problems {
		if i >= 12 {
			break
		}
		t.Log(problem)
	}
	t.Logf("%d problems across %d cases", len(problems), len(cases))
	if len(problems) > 0 {
		t.Fail()
	}
}
