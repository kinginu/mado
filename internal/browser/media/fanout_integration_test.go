package media

import "testing"

// A flood of frames never drops a text message (DESIGN §36.25).
func TestFanoutTextSurvivesFrames(t *testing.T) {
	var f Fanout
	s, cancel := f.Subscribe("b", 8)
	defer cancel()
	f.Publish("b", Msg{Data: []byte(`{"t":"state"}`)})
	for i := 0; i < 100; i++ {
		f.Publish("b", Msg{Binary: true, Data: []byte{byte(i)}})
	}
	if len(s.T) != 1 || string((<-s.T).Data) != `{"t":"state"}` {
		t.Fatal("the text message was dropped")
	}
	if len(s.C) != 8 || s.Dropped.Load() != 92 {
		t.Fatalf("frames: %d queued, %d dropped", len(s.C), s.Dropped.Load())
	}
}
