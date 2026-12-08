package main

// Desktop chat attachments (docs/team-os.md §13 and the desktop UX plan §4.6):
// desktop messages store a bare JSON array of artifact ids while channels
// store InboundFile objects. The turn transcript must resolve desktop ids into
// a readable form — images as vision blocks on the triggering message,
// everything else as artifact_read pointers.

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/workspace"
)

type fakeArtifactSource struct {
	artifacts map[string]workspace.Artifact
}

func (f *fakeArtifactSource) GetArtifactRange(_ context.Context, id string, _, _ int) (workspace.Artifact, error) {
	if artifact, ok := f.artifacts[id]; ok {
		return artifact, nil
	}
	return workspace.Artifact{}, workspace.ErrNotFound
}

func attachmentTestPNG() []byte {
	canvas := image.NewRGBA(image.Rect(0, 0, 2, 2))
	canvas.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, canvas); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

func attachmentTestArtifact(id, title, mime, content string) workspace.Artifact {
	return workspace.Artifact{ID: id, Title: title, MimeType: mime, Content: content}
}

func TestConversationAttachmentIDsFromDesktopPayload(t *testing.T) {
	require.Equal(t, []string{"art-1", "art-2"}, conversationAttachmentIDs([]byte(`["art-1","art-2"]`)))
	// Channel shape (InboundFile objects) never parses as string ids.
	require.Nil(t, conversationAttachmentIDs([]byte(`[{"Name":"a.txt","Ref":"mxc://hs/file-a"}]`)))
	require.Nil(t, conversationAttachmentIDs([]byte(`[]`)))
	require.Nil(t, conversationAttachmentIDs(nil))
}

func TestConversationMessageForModelAttachesImageVisionBlock(t *testing.T) {
	source := &fakeArtifactSource{artifacts: map[string]workspace.Artifact{
		"art-shot": attachmentTestArtifact("art-shot", "screenshot.png", "application/octet-stream-base64", string(attachmentTestPNG())),
	}}
	message := workspace.ConversationMessage{
		Content:     []byte(`{"text":"Что на изображении?"}`),
		Attachments: []byte(`["art-shot"]`),
	}
	text, images := conversationMessageForModel(context.Background(), source, message, true)
	require.Contains(t, text, "Что на изображении?")
	require.Contains(t, text, "screenshot.png")
	require.Contains(t, text, "vision block")
	require.Len(t, images, 1)
	require.Equal(t, "image/png", images[0].MIMEType)
	require.NotEmpty(t, images[0].Data)
}

func TestConversationMessageForModelNonImageArtifactKeepsPointer(t *testing.T) {
	source := &fakeArtifactSource{artifacts: map[string]workspace.Artifact{
		"art-note": attachmentTestArtifact("art-note", "notes.md", "text/markdown", "# Notes\nbody"),
	}}
	message := workspace.ConversationMessage{
		Content:     []byte(`{"text":"Разбери файл"}`),
		Attachments: []byte(`["art-note"]`),
	}
	text, images := conversationMessageForModel(context.Background(), source, message, true)
	require.Contains(t, text, "notes.md")
	require.Contains(t, text, "artifact_read")
	require.Empty(t, images)
}

func TestConversationMessageForModelMissingArtifactReportsUnavailable(t *testing.T) {
	message := workspace.ConversationMessage{
		Content:     []byte(`{"text":"смотри"}`),
		Attachments: []byte(`["art-gone"]`),
	}
	text, images := conversationMessageForModel(context.Background(), &fakeArtifactSource{}, message, true)
	require.Contains(t, text, "art-gone недоступно")
	require.Empty(t, images)
}

func TestConversationMessageForModelOlderMessageSkipsVisionBlocks(t *testing.T) {
	source := &fakeArtifactSource{artifacts: map[string]workspace.Artifact{
		"art-shot": attachmentTestArtifact("art-shot", "screenshot.png", "application/octet-stream-base64", string(attachmentTestPNG())),
	}}
	message := workspace.ConversationMessage{
		Content:     []byte(`{"text":"старое сообщение"}`),
		Attachments: []byte(`["art-shot"]`),
	}
	text, images := conversationMessageForModel(context.Background(), source, message, false)
	require.Contains(t, text, "artifact_read")
	require.Empty(t, images)
}

func TestConversationMessageForModelChannelFilesUnchanged(t *testing.T) {
	message := workspace.ConversationMessage{
		Content:     []byte(`{"text":"смотри"}`),
		Attachments: []byte(`[{"Name":"a.txt","Ref":"mxc://hs/file-a"}]`),
	}
	text, images := conversationMessageForModel(context.Background(), &fakeArtifactSource{}, message, true)
	require.Contains(t, text, "Вложения (JSON):")
	require.Contains(t, text, "a.txt")
	require.Empty(t, images)
}

func TestAttachmentArtifactPayloadDecodesBase64Binaries(t *testing.T) {
	raw := attachmentTestPNG()
	encoded := attachmentTestArtifact("art-b", "b.png", "application/octet-stream-base64", string(raw))
	require.Equal(t, raw, attachmentArtifactPayload(encoded))
	plain := attachmentTestArtifact("art-t", "t.md", "text/markdown", "# текст")
	require.Equal(t, []byte("# текст"), attachmentArtifactPayload(plain))
}
