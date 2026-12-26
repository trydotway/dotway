package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
)

// parseLaunchdRegistration reads the ProgramArguments of the property list
// written by renderLaunchd. Any other layout is not a Dotway registration.
func parseLaunchdRegistration(raw []byte) (Config, error) {
	invalid := errors.New("background registration is not a generated launch agent")
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	var args []string
	var text []byte
	found, inKey, inArray, inString, isArguments := false, false, false, false, false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Config{}, invalid
		}
		switch value := token.(type) {
		case xml.StartElement:
			text = text[:0]
			switch value.Name.Local {
			case "key":
				inKey = true
			case "array":
				if isArguments {
					if found {
						return Config{}, invalid
					}
					found, inArray = true, true
				}
			case "string":
				inString = true
			default:
				if inArray {
					return Config{}, invalid
				}
			}
		case xml.CharData:
			if inKey || inString {
				text = append(text, value...)
			}
		case xml.EndElement:
			switch value.Name.Local {
			case "key":
				inKey, isArguments = false, string(text) == "ProgramArguments"
			case "array":
				inArray, isArguments = false, false
			case "string":
				if inArray {
					args = append(args, string(text))
				}
				inString = false
			}
		}
	}
	if !found {
		return Config{}, invalid
	}
	return configFromServiceArgs(args)
}
