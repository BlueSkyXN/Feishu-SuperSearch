// Package docfragment 检查飞书文档局部读取的响应边界。
package docfragment

import (
	"encoding/xml"
	"io"
	"strings"
)

// 局部读取应返回带 fragment 外层的 DocxXML。旧后端忽略范围参数时，不能把全文当成片段。
func Matches(content, scope string) bool {
	decoder := xml.NewDecoder(strings.NewReader(strings.TrimSpace(content)))
	found := false
	for {
		token, err := decoder.Token()
		if err != nil {
			return err == io.EOF && found
		}
		switch t := token.(type) {
		case xml.ProcInst, xml.Comment:
			continue
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return false
			}
		case xml.StartElement:
			if found || t.Name.Local != "fragment" {
				return false
			}
			for _, attr := range t.Attr {
				if attr.Name.Local == "mode" && attr.Value != scope {
					return false
				}
			}
			if decoder.Skip() != nil {
				return false
			}
			found = true
		default:
			return false
		}
	}
}
