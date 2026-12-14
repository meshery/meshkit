package utils

import (
	"bytes"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
)

const XMLTAG = "<?xml version=\"1.0\" encoding=\"UTF-8\"?><!DOCTYPE svg>"

type xmlTokenEncoder interface {
	EncodeToken(xml.Token) error
	Flush() error
}

var newXMLTokenEncoder = func(w io.Writer) xmlTokenEncoder {
	return xml.NewEncoder(w)
}

// UpdateSVGString updates the width and height attributes of an SVG file and returns the modified SVG as a string.
func UpdateSVGString(svgStr string, width, height int, skipHeader bool) (string, error) {
	// Create a reader for the SVG string.
	r := strings.NewReader(svgStr)

	// Create a decoder for the SVG string.
	d := xml.NewDecoder(r)

	// Create a buffer for the modified SVG string.
	var b bytes.Buffer

	// Create an encoder for the buffer.
	e := newXMLTokenEncoder(&b)

	// Iterate through the tokens in the SVG string.
	for {
		// Read the next token.
		t, err := d.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return "", err
		}

		// If the token is an element name, check if it is an "svg" element.
		if se, ok := t.(xml.StartElement); ok {
			if se.Name.Local == "svg" {
				// Set the width and height attributes to the desired values.
				updatedH := false
				updatedW := false
				xmlnsindex := -1
				for i, a := range se.Attr {
					switch a.Name.Local {
					case "width":
						se.Attr[i].Value = strconv.Itoa(width)
						updatedW = true
					case "height":
						se.Attr[i].Value = strconv.Itoa(height)
						updatedH = true
					case "xmlns":
						xmlnsindex = i
					}
				}
				if !updatedH {
					se.Attr = append(se.Attr, xml.Attr{
						Name: xml.Name{
							Local: "height",
						},
						Value: strconv.Itoa(height),
					})
				}
				if !updatedW {
					se.Attr = append(se.Attr, xml.Attr{
						Name: xml.Name{
							Local: "width",
						},
						Value: strconv.Itoa(width),
					})
				}
				if xmlnsindex > -1 {
					se.Attr = append(se.Attr[0:xmlnsindex], se.Attr[xmlnsindex+1:]...)
				}
			} else {
				for i, a := range se.Attr {
					xmlnsindex := -1
					if a.Name.Local == "xmlns" {
						xmlnsindex = i
					}
					if xmlnsindex > -1 {
						se.Attr = append(se.Attr[0:xmlnsindex], se.Attr[xmlnsindex+1:]...)
				// Drop xmlns from every other element. Filtering into a new slice
				// avoids deleting from se.Attr while ranging over it, which shifted
				// the remaining attributes under the loop.
				kept := se.Attr[:0:0]
				for _, a := range se.Attr {
					if a.Name.Local != "xmlns" {
						kept = append(kept, a)
					}
				}
				se.Attr = kept
			}
			t = se
		}
		// Write the modified token to the buffer.
		if err := e.EncodeToken(t); err != nil {
			return "", err
		}
	}

	// Flush the encoder's buffer to the buffer.
	if err := e.Flush(); err != nil {
		return "", err
	}
	var svg string
	if b.String() != "" && !skipHeader {
		svg = XMLTAG + b.String()
	} else {
		svg = b.String()
	}
	return svg, nil
}
