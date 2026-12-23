// Copyright 2014 Manu Martinez-Almeida.  All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package common

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

type stringWriter interface {
	io.Writer
	writeString(string) (int, error)
}

type stringWrapper struct {
	io.Writer
}

func (w stringWrapper) writeString(str string) (int, error) {
	return w.Writer.Write([]byte(str))
}

func checkWriter(writer io.Writer) stringWriter {
	if w, ok := writer.(stringWriter); ok {
		return w
	} else {
		return stringWrapper{writer}
	}
}

// Server-Sent Events
// W3C Working Draft 29 October 2009
// http://www.w3.org/TR/2009/WD-eventsource-20091029/

var writeContentType = []string{"text/event-stream"}
var noCache = []string{"no-cache"}

var fieldReplacer = strings.NewReplacer(
	"\n", "\\n",
	"\r", "\\r")

var dataReplacer = strings.NewReplacer(
	"\n", "\n",
	"\r", "\\r")

// SSEFrame renders one data frame with an optional event name. As with
// CustomEvent, callers must serialize writes to the same stream.
type SSEFrame struct {
	Event string
	Data  string
}

var sseFrameBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func (f SSEFrame) WriteContentType(w http.ResponseWriter) {
	CustomEvent{}.WriteContentType(w)
}

func (f SSEFrame) Render(w http.ResponseWriter) error {
	f.WriteContentType(w)
	buf := sseFrameBuffers.Get().(*bytes.Buffer)
	buf.Grow(len(f.Event) + len(f.Data) + len("event: \ndata: \n\n"))
	if f.Event != "" {
		buf.WriteString("event: ")
		writeSSEText(buf, f.Event)
		buf.WriteByte('\n')
	}
	buf.WriteString("data: ")
	writeSSEText(buf, f.Data)
	buf.WriteString("\n\n")

	// Gin wrappers may intercept only Write. Like CustomEvent, ignore write
	// errors here so Gin does not abort the stream before the caller flushes.
	_, _ = w.Write(buf.Bytes())
	if buf.Cap() <= 16<<10 {
		buf.Reset()
		sseFrameBuffers.Put(buf)
	}
	return nil
}

func writeSSEText(buf *bytes.Buffer, text string) {
	for {
		part, rest, found := strings.Cut(text, "\r")
		buf.WriteString(part)
		if !found {
			return
		}
		buf.WriteString(`\r`)
		text = rest
	}
}

// CustomEvent does not synchronize writes to the response writer. Streaming
// callers must serialize event writes at the stream level.
type CustomEvent struct {
	Event string
	Id    string
	Retry uint
	Data  interface{}
}

func encode(writer io.Writer, event CustomEvent) error {
	w := checkWriter(writer)
	return writeData(w, event.Data)
}

func writeData(w stringWriter, data interface{}) error {
	dataReplacer.WriteString(w, fmt.Sprint(data))
	if strings.HasPrefix(data.(string), "data") {
		w.writeString("\n\n")
	}
	return nil
}

func (r CustomEvent) Render(w http.ResponseWriter) error {
	r.WriteContentType(w)
	return encode(w, r)
}

func (r CustomEvent) WriteContentType(w http.ResponseWriter) {
	header := w.Header()
	header["Content-Type"] = writeContentType

	if _, exist := header["Cache-Control"]; !exist {
		header["Cache-Control"] = noCache
	}
}
