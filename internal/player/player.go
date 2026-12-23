package player

import (
	"context"
	"fmt"
	"math"
	"os"
	"sync"
	"time"

	"github.com/gopxl/beep/v2"
	"github.com/gopxl/beep/v2/effects"
	"github.com/gopxl/beep/v2/speaker"
	"github.com/gopxl/beep/v2/wav"
)

const targetSampleRate = beep.SampleRate(44100)

type Item struct {
	JobID     string
	AudioPath string
	Text      string
}

type State struct {
	Playing        bool    `json:"playing"`
	Paused         bool    `json:"paused"`
	CurrentJobID   string  `json:"current_job_id,omitempty"`
	CurrentText    string  `json:"current_text,omitempty"`
	QueueLength    int     `json:"queue_length"`
	Volume         float64 `json:"volume"`
	Muted          bool    `json:"muted"`
	SpeakerReady   bool    `json:"speaker_ready"`
	SpeakerErrText string  `json:"speaker_error,omitempty"`
}

type Hooks struct {
	OnStart    func(jobID string)
	OnFinish   func(jobID string, completed bool)
	OnStateChg func(state State)
}

type Player struct {
	mu           sync.Mutex
	cond         *sync.Cond
	queue        []Item
	closed       bool
	speakerOnce  sync.Once
	speakerErr   error
	speakerReady bool

	playing    bool
	paused     bool
	current    *Item
	activeCtrl *beep.Ctrl
	activeVol  *effects.Volume
	skipCh     chan struct{}

	volume float64
	muted  bool
	hooks  Hooks
}

func New(initialVolume float64, initialMuted bool, hooks Hooks) *Player {
	if initialVolume < 0 {
		initialVolume = 0
	}
	if initialVolume > 1 {
		initialVolume = 1
	}
	p := &Player{
		volume: initialVolume,
		muted:  initialMuted,
		hooks:  hooks,
	}
	p.cond = sync.NewCond(&p.mu)
	return p
}

// Start runs the serial playback loop until ctx is canceled or Close is called.
func (p *Player) Start(ctx context.Context) {
	go func() {
		<-ctx.Done()
		p.Close()
	}()

	go p.loop()
}

func (p *Player) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.queue = nil
	p.paused = false
	if p.speakerReady {
		speaker.Clear()
	}
	if p.skipCh != nil {
		select {
		case <-p.skipCh:
		default:
			close(p.skipCh)
		}
	}
	p.cond.Broadcast()
	p.mu.Unlock()
}

func (p *Player) Enqueue(item Item) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.queue = append(p.queue, item)
	p.cond.Signal()
	st := p.stateLocked()
	p.mu.Unlock()
	p.notifyState(st)
}

func (p *Player) State() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stateLocked()
}

func (p *Player) stateLocked() State {
	st := State{
		Playing:      p.playing,
		Paused:       p.paused,
		QueueLength:  len(p.queue),
		Volume:       p.volume,
		Muted:        p.muted,
		SpeakerReady: p.speakerReady,
	}
	if p.current != nil {
		st.CurrentJobID = p.current.JobID
		st.CurrentText = p.current.Text
	}
	if p.speakerErr != nil {
		st.SpeakerErrText = p.speakerErr.Error()
	}
	return st
}

func (p *Player) notifyState(st State) {
	if p.hooks.OnStateChg != nil {
		p.hooks.OnStateChg(st)
	}
}

func (p *Player) Pause() State {
	p.mu.Lock()
	if p.playing && p.speakerReady && p.activeCtrl != nil {
		p.paused = true
		speaker.Lock()
		p.activeCtrl.Paused = true
		speaker.Unlock()
	}
	st := p.stateLocked()
	p.mu.Unlock()
	p.notifyState(st)
	return st
}

func (p *Player) Resume() State {
	p.mu.Lock()
	p.paused = false
	if p.speakerReady && p.activeCtrl != nil {
		speaker.Lock()
		p.activeCtrl.Paused = false
		speaker.Unlock()
	}
	st := p.stateLocked()
	p.mu.Unlock()
	p.notifyState(st)
	return st
}

func (p *Player) Skip() State {
	p.mu.Lock()
	p.paused = false
	if p.speakerReady {
		speaker.Clear()
	}
	if p.skipCh != nil {
		select {
		case <-p.skipCh:
		default:
			close(p.skipCh)
		}
	}
	st := p.stateLocked()
	p.mu.Unlock()
	p.notifyState(st)
	return st
}

func (p *Player) StopAll() State {
	p.mu.Lock()
	p.queue = nil
	p.paused = false
	if p.speakerReady {
		speaker.Clear()
	}
	if p.skipCh != nil {
		select {
		case <-p.skipCh:
		default:
			close(p.skipCh)
		}
	}
	st := p.stateLocked()
	p.mu.Unlock()
	p.notifyState(st)
	return st
}

func (p *Player) SetVolume(v float64) State {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	p.mu.Lock()
	p.volume = v
	p.applyVolumeLocked()
	st := p.stateLocked()
	p.mu.Unlock()
	p.notifyState(st)
	return st
}

func (p *Player) SetMuted(m bool) State {
	p.mu.Lock()
	p.muted = m
	p.applyVolumeLocked()
	st := p.stateLocked()
	p.mu.Unlock()
	p.notifyState(st)
	return st
}

func (p *Player) applyVolumeLocked() {
	if p.speakerReady && p.activeVol != nil {
		speaker.Lock()
		p.activeVol.Volume = linearToDB(p.volume)
		p.activeVol.Silent = p.muted || p.volume <= 0.001
		speaker.Unlock()
	}
}

func linearToDB(v float64) float64 {
	if v <= 0.001 {
		return -10
	}
	// Base 2 volume: 1.0 -> 0, 0.5 -> -1, 0.25 -> -2, etc.
	return math.Log2(v) * 2
}

func (p *Player) ensureSpeaker() error {
	p.speakerOnce.Do(func() {
		bufSize := targetSampleRate.N(time.Second / 20) // 50ms buffer
		err := speaker.Init(targetSampleRate, bufSize)
		p.mu.Lock()
		if err != nil {
			p.speakerErr = err
		} else {
			p.speakerReady = true
		}
		p.mu.Unlock()
	})
	p.mu.Lock()
	err := p.speakerErr
	p.mu.Unlock()
	return err
}

func (p *Player) loop() {
	for {
		p.mu.Lock()
		for len(p.queue) == 0 && !p.closed {
			p.cond.Wait()
		}
		if p.closed {
			p.mu.Unlock()
			return
		}
		item := p.queue[0]
		p.queue = p.queue[1:]
		p.mu.Unlock()

		p.playOne(item)
	}
}

func (p *Player) playOne(item Item) {
	if err := p.ensureSpeaker(); err != nil {
		p.mu.Lock()
		st := p.stateLocked()
		p.mu.Unlock()
		p.notifyState(st)
		if p.hooks.OnFinish != nil {
			p.hooks.OnFinish(item.JobID, false)
		}
		return
	}

	f, err := os.Open(item.AudioPath)
	if err != nil {
		if p.hooks.OnFinish != nil {
			p.hooks.OnFinish(item.JobID, false)
		}
		return
	}
	defer f.Close()

	streamer, format, err := wav.Decode(f)
	if err != nil {
		if p.hooks.OnFinish != nil {
			p.hooks.OnFinish(item.JobID, false)
		}
		return
	}
	defer streamer.Close()

	var stream beep.Streamer = streamer
	if format.SampleRate != targetSampleRate {
		stream = beep.Resample(4, format.SampleRate, targetSampleRate, streamer)
	}

	doneCh := make(chan struct{})
	skipCh := make(chan struct{})

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.paused = false
	ctrl := &beep.Ctrl{Streamer: stream, Paused: false}
	vol := &effects.Volume{
		Streamer: ctrl,
		Base:     2,
		Volume:   linearToDB(p.volume),
		Silent:   p.muted || p.volume <= 0.001,
	}
	p.playing = true
	p.current = &item
	p.activeCtrl = ctrl
	p.activeVol = vol
	p.skipCh = skipCh
	st := p.stateLocked()

	// Register playback while holding p.mu so Skip/StopAll/Close cannot race
	// ahead of speaker.Play and leave an orphaned active stream after streamer.Close().
	speaker.Play(beep.Seq(vol, beep.Callback(func() {
		close(doneCh)
	})))
	p.mu.Unlock()

	if p.hooks.OnStart != nil {
		p.hooks.OnStart(item.JobID)
	}
	p.notifyState(st)

	completed := false
	select {
	case <-doneCh:
		completed = true
	case <-skipCh:
		select {
		case <-doneCh:
			completed = true
		default:
			completed = false
		}
	}

	p.mu.Lock()
	// Ensure speaker has fully detached this stream before deferred Close() runs.
	if !completed && p.speakerReady {
		speaker.Clear()
	}
	p.playing = false
	p.paused = false
	p.current = nil
	p.activeCtrl = nil
	p.activeVol = nil
	p.skipCh = nil
	st = p.stateLocked()
	p.mu.Unlock()

	if p.hooks.OnFinish != nil {
		p.hooks.OnFinish(item.JobID, completed)
	}
	p.notifyState(st)
}

// ProbeWAVDurationMs inspects a WAV file and returns its duration in milliseconds.
func ProbeWAVDurationMs(filePath string) (int64, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return 0, fmt.Errorf("open wav: %w", err)
	}
	defer f.Close()

	streamer, format, err := wav.Decode(f)
	if err != nil {
		return 0, fmt.Errorf("decode wav: %w", err)
	}
	defer streamer.Close()

	return format.SampleRate.D(streamer.Len()).Milliseconds(), nil
}
