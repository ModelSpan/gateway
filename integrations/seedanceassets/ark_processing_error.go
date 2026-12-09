package seedanceassets

import "strings"

type arkProcessingError struct{ Code, Message string }

var arkProcessingMessages = map[string]string{
	"FaceMismatch":                       "The face in the asset did not match the reference.",
	"TranscodingFailed":                  "The media could not be transcoded. Re-encode it and register it again.",
	"ContentRestricted":                  "The asset was restricted during content review.",
	"DownloadFailed":                     "The media could not be downloaded. Use a publicly accessible direct URL and register the asset again.",
	"TypeMismatch":                       "The media does not match the specified AssetType.",
	"FormatUnsupported":                  "Use a supported media format that matches AssetType.",
	"FormatUndetectable":                 "The media format could not be identified. Check the file and its URL.",
	"AudioTrackRequired":                 "The media must include an audio track.",
	"AudioTrackForbidden":                "Remove the audio track from the media.",
	"DurationTooShort":                   "The media duration is below the supported minimum.",
	"DurationTooLong":                    "The media duration exceeds the supported maximum.",
	"WidthTooSmall":                      "The media width is below the supported minimum.",
	"WidthTooLarge":                      "The media width exceeds the supported maximum.",
	"HeightTooSmall":                     "The media height is below the supported minimum.",
	"HeightTooLarge":                     "The media height exceeds the supported maximum.",
	"AspectRatioTooSmall":                "The width-to-height ratio is below the supported minimum.",
	"AspectRatioTooLarge":                "The width-to-height ratio exceeds the supported maximum.",
	"FileSizeTooLarge":                   "Reduce the file size and register the asset again.",
	"PixelCountTooSmall":                 "The media contains fewer pixels than supported.",
	"PixelCountTooLarge":                 "The media exceeds the supported pixel count.",
	"FpsTooLow":                          "The frame rate is below the supported minimum.",
	"FpsTooHigh":                         "The frame rate exceeds the supported maximum.",
	"InternalError":                      "The asset could not be processed. Try registering it again later.",
	"ModerationServiceErrorUploadFailed": "Content review could not be completed. Try registering the asset again later.",
}

var arkImageProcessingMessages = map[string]string{
	"WidthTooSmall":       "The image must be at least 300 pixels wide.",
	"WidthTooLarge":       "The image width must not exceed 6000 pixels.",
	"HeightTooSmall":      "The image must be at least 300 pixels tall.",
	"HeightTooLarge":      "The image height must not exceed 6000 pixels.",
	"AspectRatioTooSmall": "The image width-to-height ratio must be at least 0.4.",
	"AspectRatioTooLarge": "The image width-to-height ratio must not exceed 2.5.",
}

// Upstream diagnostics can include signed URLs and internal account details.
// Return only documented codes and locally authored messages.
func (e *arkProcessingError) public(failed bool, assetType string) *arkProcessingError {
	fallback := &arkProcessingError{"AssetProcessingFailed", "The asset could not be processed"}
	if !failed {
		if e == nil || *e == (arkProcessingError{}) {
			return e
		}
		return fallback
	}
	if e == nil {
		return fallback
	}
	code := e.Code
	switch code {
	case "InvalidParameter.DownloadFailed", "InvalidParameter.WidthTooSmall", "InvalidParameter.WidthTooLarge",
		"InvalidParameter.HeightTooSmall", "InvalidParameter.HeightTooLarge", "InvalidParameter.AspectRatioTooSmall", "InvalidParameter.AspectRatioTooLarge":
		code = strings.TrimPrefix(code, "InvalidParameter.")
	case "InvalidParameter":
		switch e.Message {
		case "Unsupported media format.":
			code = "FormatUnsupported"
		case "The media file is too large.":
			code = "FileSizeTooLarge"
		default:
			return &arkProcessingError{e.Code, "Check the supplied media and its parameters."}
		}
	case "PolicyViolation", "InputTextSensitiveContentDetected", "InputImageSensitiveContentDetected", "InputVideoSensitiveContentDetected", "InputAudioSensitiveContentDetected",
		"InputTextSensitiveContentDetected.PolicyViolation", "InputImageSensitiveContentDetected.PolicyViolation", "InputVideoSensitiveContentDetected.PolicyViolation", "InputAudioSensitiveContentDetected.PolicyViolation":
		code = "ContentRestricted"
	}
	if assetType == "Image" {
		if message := arkImageProcessingMessages[code]; message != "" {
			return &arkProcessingError{e.Code, message}
		}
	}
	if message := arkProcessingMessages[code]; message != "" {
		return &arkProcessingError{e.Code, message}
	}
	return fallback
}
