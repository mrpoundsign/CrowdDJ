package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
)

const (
	maxSABRRedirects        = 5
	maxSABREmptyResponses   = 4
	maxSABRTransientRetries = 4
	maxSABRBackoff          = 5 * time.Second
	defaultSABRBandwidthBps = 5_000_000
	sabrContentType         = "application/vnd.yt-ump"
	sabrRequestContentType  = "application/x-protobuf"
	sabrDefaultOrigin       = "https://music.youtube.com"
	sabrDefaultReferer      = "https://music.youtube.com/"
)

// selectBestSABRFormat picks the highest-quality audio format from a SABR session,
// preserving CrowdDJ's Premium Opus/AAC priority while preferring standard stereo over DRC/VB.
func selectBestSABRFormat(formats []ytauth.SABRFormat) (*ytauth.SABRFormat, error) {
	var premiumOpus []ytauth.SABRFormat
	var premiumAAC []ytauth.SABRFormat
	var opusWebm []ytauth.SABRFormat
	var aacMp4 []ytauth.SABRFormat
	var fallbackAudio []ytauth.SABRFormat

	for _, f := range formats {
		mime := strings.ToLower(strings.TrimSpace(f.MimeType))
		if !strings.HasPrefix(mime, "audio/") {
			continue
		}
		isOpusWebm := strings.HasPrefix(mime, "audio/webm") && strings.Contains(mime, "opus")
		isAACMp4 := strings.HasPrefix(mime, "audio/mp4") && strings.Contains(mime, "mp4a")

		switch {
		case isOpusWebm && (f.Itag == 774 || f.Bitrate >= 200000):
			premiumOpus = append(premiumOpus, f)
		case isAACMp4 && (f.Itag == 141 || f.Bitrate >= 200000):
			premiumAAC = append(premiumAAC, f)
		case isOpusWebm:
			opusWebm = append(opusWebm, f)
		case isAACMp4:
			aacMp4 = append(aacMp4, f)
		default:
			fallbackAudio = append(fallbackAudio, f)
		}
	}

	pickBest := func(list []ytauth.SABRFormat) *ytauth.SABRFormat {
		sort.SliceStable(list, func(i, j int) bool {
			iPlain := !list[i].IsDRC && !list[i].IsVB
			jPlain := !list[j].IsDRC && !list[j].IsVB
			if iPlain != jPlain {
				return iPlain
			}
			return list[i].Bitrate > list[j].Bitrate
		})
		chosen := list[0]
		return &chosen
	}

	switch {
	case len(premiumOpus) > 0:
		return pickBest(premiumOpus), nil
	case len(premiumAAC) > 0:
		return pickBest(premiumAAC), nil
	case len(opusWebm) > 0:
		return pickBest(opusWebm), nil
	case len(aacMp4) > 0:
		return pickBest(aacMp4), nil
	case len(fallbackAudio) > 0:
		return pickBest(fallbackAudio), nil
	default:
		return nil, errors.New("no compatible SABR audio stream format found")
	}
}

func setQueryParamPreservingOrder(rawURL, key, value string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	encodedVal := url.QueryEscape(value)
	if u.RawQuery == "" {
		u.RawQuery = key + "=" + encodedVal
		return u.String()
	}
	parts := strings.Split(u.RawQuery, "&")
	replaced := false
	kept := make([]string, 0, len(parts)+1)
	for _, part := range parts {
		if part == "" {
			continue
		}
		k := part
		if before, _, ok := strings.Cut(part, "="); ok {
			k = before
		}
		if unescaped, uErr := url.QueryUnescape(k); uErr == nil {
			k = unescaped
		}
		if strings.EqualFold(k, key) {
			if !replaced {
				kept = append(kept, key+"="+encodedVal)
				replaced = true
			}
			continue
		}
		kept = append(kept, part)
	}
	if !replaced {
		kept = append(kept, key+"="+encodedVal)
	}
	u.RawQuery = strings.Join(kept, "&")
	return u.String()
}

type sabrPendingSegment struct {
	header      sabrMediaHeader
	chunks      [][]byte
	loadedBytes int64
}

type sabrAudioReader struct {
	ctx       context.Context
	client    *http.Client
	refreshFn func(context.Context) (*ytauth.SABRSession, error)
	refreshed bool
	startedAt time.Time

	videoID             string
	curURL              string
	userAgent           string
	ustreamerConfig     []byte
	baseClientAbrState  []byte
	baseStreamerContext []byte
	selectedFormat      sabrFormatID
	audioTrackID        string
	drcEnabled          bool
	approxDurationMs    int64

	requestNumber  int
	bandwidthBps   int64
	backoffMs      int
	playbackCookie []byte
	sabrContexts   map[int32][]byte
	activeContexts map[int32]struct{}

	trackInitialized bool
	endSegmentNum    int32
	endOfTrackSeen   bool

	pendingSegments map[uint32]*sabrPendingSegment
	completedSegs   map[int32]bool
	hasBufRange     bool
	bufStartSeg     int32
	bufEndSeg       int32
	bufStartMs      int64
	bufEndMs        int64
	playerTimeMs    int64

	readySegments map[int32][]byte
	nextEmitSeg   int32
	outBuf        []byte
	outOff        int
	eof           bool
	closed        bool
}

func openSABRAudioStream(
	ctx context.Context,
	client *http.Client,
	sess *ytauth.SABRSession,
	refreshFn func(context.Context) (*ytauth.SABRSession, error),
) (io.ReadCloser, error) {
	if sess == nil || strings.TrimSpace(sess.ServerURL) == "" {
		return nil, errors.New("empty SABR session")
	}
	if client == nil {
		client = http.DefaultClient
	}

	initParts := extractInitialABRParts(sess.InitialABRRequest)

	var selFmt sabrFormatID
	var audioTrackID string
	var drcEnabled bool
	var approxDurMs int64

	switch {
	case len(sess.AudioFormats) > 0:
		chosen, err := selectBestSABRFormat(sess.AudioFormats)
		if err != nil {
			return nil, err
		}
		selFmt = sabrFormatID{
			Itag:         chosen.Itag,
			LastModified: chosen.LastModified,
			XTags:        chosen.XTags,
		}
		audioTrackID = chosen.AudioTrackID
		drcEnabled = chosen.IsDRC && !chosen.IsVB
		approxDurMs = chosen.ApproxDurationMs
	case len(initParts.selectedAudioFormatIDs) > 0:
		selFmt = initParts.selectedAudioFormatIDs[0]
	default:
		return nil, errors.New("SABR session has no audio formats")
	}

	ustreamerCfg := sess.UstreamerConfig
	if len(ustreamerCfg) == 0 {
		ustreamerCfg = initParts.ustreamerConfig
	}

	r := &sabrAudioReader{
		ctx:                 ctx,
		client:              client,
		refreshFn:           refreshFn,
		startedAt:           time.Now(),
		videoID:             sess.VideoID,
		curURL:              sess.ServerURL,
		userAgent:           sess.UserAgent,
		ustreamerConfig:     append([]byte(nil), ustreamerCfg...),
		baseClientAbrState:  initParts.baseClientAbrState,
		baseStreamerContext: initParts.baseStreamerContext,
		selectedFormat:      selFmt,
		audioTrackID:        audioTrackID,
		drcEnabled:          drcEnabled,
		approxDurationMs:    approxDurMs,
		bandwidthBps:        defaultSABRBandwidthBps,
		sabrContexts:        make(map[int32][]byte),
		activeContexts:      make(map[int32]struct{}),
		pendingSegments:     make(map[uint32]*sabrPendingSegment),
		completedSegs:       make(map[int32]bool),
		readySegments:       make(map[int32][]byte),
	}

	if err := r.fetchUntilReadable(); err != nil {
		return nil, err
	}
	if len(r.outBuf) < 8 || !audio.IsSupportedContainerHeader(r.outBuf[:8]) {
		var hdr []byte
		if len(r.outBuf) > 0 {
			hdr = r.outBuf[:min(len(r.outBuf), 8)]
		}
		return nil, fmt.Errorf("unsupported SABR audio container header: %x", hdr)
	}

	return r, nil
}

func (r *sabrAudioReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if r.closed {
			return 0, io.EOF
		}
		if r.outOff < len(r.outBuf) {
			n := copy(p, r.outBuf[r.outOff:])
			r.outOff += n
			if r.outOff >= len(r.outBuf) {
				r.outBuf = r.outBuf[:0]
				r.outOff = 0
			}
			return n, nil
		}
		if r.eof {
			return 0, io.EOF
		}
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		if err := r.fetchUntilReadable(); err != nil {
			return 0, err
		}
	}
}

func (r *sabrAudioReader) Close() error {
	r.closed = true
	r.outBuf = nil
	r.readySegments = nil
	r.pendingSegments = nil
	return nil
}

func (r *sabrAudioReader) applySessionRefresh(sess *ytauth.SABRSession) error {
	if sess == nil || strings.TrimSpace(sess.ServerURL) == "" {
		return errors.New("refreshed SABR session is empty")
	}
	initParts := extractInitialABRParts(sess.InitialABRRequest)
	r.curURL = sess.ServerURL
	if sess.UserAgent != "" {
		r.userAgent = sess.UserAgent
	}
	if len(sess.UstreamerConfig) > 0 {
		r.ustreamerConfig = append([]byte(nil), sess.UstreamerConfig...)
	} else if len(initParts.ustreamerConfig) > 0 {
		r.ustreamerConfig = append([]byte(nil), initParts.ustreamerConfig...)
	}
	if len(initParts.baseClientAbrState) > 0 {
		r.baseClientAbrState = initParts.baseClientAbrState
	}
	if len(initParts.baseStreamerContext) > 0 {
		r.baseStreamerContext = initParts.baseStreamerContext
	}
	r.playbackCookie = nil
	clear(r.sabrContexts)
	clear(r.activeContexts)
	r.backoffMs = 0
	return nil
}

func (r *sabrAudioReader) buildNextRequestBody() []byte {
	var initFmt *sabrFormatID
	if r.trackInitialized {
		fmtCopy := r.selectedFormat
		initFmt = &fmtCopy
	}
	var bufRange *sabrBufferedRange
	if r.hasBufRange && r.bufEndSeg >= r.bufStartSeg {
		durMs := max(r.bufEndMs-r.bufStartMs, 0)
		bufRange = &sabrBufferedRange{
			FormatID:          r.selectedFormat,
			StartTimeMs:       r.bufStartMs,
			DurationMs:        durMs,
			StartSegmentIndex: r.bufStartSeg,
			EndSegmentIndex:   r.bufEndSeg,
		}
	}

	var activeCtxList []sabrContextUpdate
	var unsentCtxList []int32
	if len(r.sabrContexts) > 0 {
		keys := make([]int32, 0, len(r.sabrContexts))
		for k := range r.sabrContexts {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if _, active := r.activeContexts[k]; active {
				activeCtxList = append(activeCtxList, sabrContextUpdate{
					Type:  k,
					Value: r.sabrContexts[k],
				})
			} else {
				unsentCtxList = append(unsentCtxList, k)
			}
		}
	}

	elapsedMs := max(time.Since(r.startedAt).Milliseconds(), 0)
	return buildSABRRequest(sabrRequestParams{
		BaseClientAbrState:  r.baseClientAbrState,
		BaseStreamerContext: r.baseStreamerContext,
		UstreamerConfig:     r.ustreamerConfig,
		SelectedFormat:      r.selectedFormat,
		InitFormat:          initFmt,
		BufferedRange:       bufRange,
		PlayerTimeMs:        r.playerTimeMs,
		ElapsedWallTimeMs:   elapsedMs,
		BandwidthBps:        r.bandwidthBps,
		AudioTrackID:        r.audioTrackID,
		DRCEnabled:          r.drcEnabled,
		PlaybackCookie:      r.playbackCookie,
		SabrContexts:        activeCtxList,
		UnsentSabrContexts:  unsentCtxList,
	})
}

func (r *sabrAudioReader) sleepBackoff(d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if testing.Testing() && d > 50*time.Millisecond {
		d = 50 * time.Millisecond
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r *sabrAudioReader) fetchUntilReadable() error {
	emptyCount := 0
	redirectCount := 0
	transientRetries := 0
	spsRejectCount := 0

	for r.outOff >= len(r.outBuf) && !r.eof {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if r.backoffMs > 0 {
			waitDur := min(time.Duration(r.backoffMs)*time.Millisecond, maxSABRBackoff)
			r.backoffMs = 0
			if err := r.sleepBackoff(waitDur); err != nil {
				return err
			}
		}

		reqURL := setQueryParamPreservingOrder(r.curURL, "rn", strconv.Itoa(r.requestNumber))
		r.requestNumber++

		bodyBytes := r.buildNextRequestBody()
		req, err := http.NewRequestWithContext(r.ctx, http.MethodPost, reqURL, bytes.NewReader(bodyBytes))
		if err != nil {
			return fmt.Errorf("build SABR request: %w", err)
		}
		req.Header.Set("Content-Type", sabrRequestContentType)
		req.Header.Set("Accept", sabrContentType)
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Origin", sabrDefaultOrigin)
		req.Header.Set("Referer", sabrDefaultReferer)
		if r.userAgent != "" {
			req.Header.Set("User-Agent", r.userAgent)
		}

		reqStart := time.Now()
		resp, err := r.client.Do(req)
		if err != nil {
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			transientRetries++
			if transientRetries > maxSABRTransientRetries {
				return fmt.Errorf("SABR POST failed: %w", err)
			}
			if sErr := r.sleepBackoff(time.Duration(transientRetries) * 250 * time.Millisecond); sErr != nil {
				return sErr
			}
			continue
		}

		if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusGone) && r.refreshFn != nil && !r.refreshed {
			_ = resp.Body.Close()
			r.refreshed = true
			refreshCtx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
			newSess, rErr := r.refreshFn(refreshCtx)
			cancel()
			if rErr == nil {
				if applyErr := r.applySessionRefresh(newSess); applyErr == nil {
					continue
				}
			}
			return &httpStatusError{StatusCode: resp.StatusCode}
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			if resp.StatusCode >= 500 && transientRetries < maxSABRTransientRetries {
				transientRetries++
				if sErr := r.sleepBackoff(time.Duration(transientRetries) * 250 * time.Millisecond); sErr != nil {
					return sErr
				}
				continue
			}
			return &httpStatusError{StatusCode: resp.StatusCode}
		}

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if ct != "" && !strings.Contains(ct, sabrContentType) {
			_ = resp.Body.Close()
			return fmt.Errorf("unexpected SABR content-type: %s", ct)
		}

		outcome, parseErr := r.consumeUMPResponse(resp.Body, reqStart)
		_ = resp.Body.Close()
		if parseErr != nil {
			return parseErr
		}
		transientRetries = 0

		if outcome.reloadRequested && r.refreshFn != nil && !r.refreshed {
			r.refreshed = true
			refreshCtx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
			newSess, rErr := r.refreshFn(refreshCtx)
			cancel()
			if rErr != nil {
				return fmt.Errorf("SABR reload session failed: %w", rErr)
			}
			if applyErr := r.applySessionRefresh(newSess); applyErr != nil {
				return applyErr
			}
			continue
		}

		if outcome.spsRejected {
			spsRejectCount++
			if spsRejectCount == 1 && r.refreshFn != nil && !r.refreshed {
				r.refreshed = true
				refreshCtx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
				newSess, rErr := r.refreshFn(refreshCtx)
				cancel()
				if rErr == nil {
					if applyErr := r.applySessionRefresh(newSess); applyErr == nil {
						continue
					}
				}
			}
			maxRetries := max(outcome.spsMaxRetries, 5)
			if spsRejectCount >= maxRetries {
				return fmt.Errorf("SABR stream protection rejected (%d attempts)", spsRejectCount)
			}
		}

		r.drainReadySegments()

		if r.endSegmentNum > 0 && r.completedSegs[r.endSegmentNum] {
			r.eof = true
			break
		}
		if r.endOfTrackSeen && r.hasBufRange {
			r.eof = true
			break
		}
		if r.outOff < len(r.outBuf) {
			break
		}
		if outcome.redirected {
			redirectCount++
			if redirectCount > maxSABRRedirects {
				return fmt.Errorf("too many SABR redirects (%d)", maxSABRRedirects)
			}
			continue
		}
		if outcome.spsPending || outcome.spsRejected {
			emptyCount++
			if emptyCount > maxSABREmptyResponses {
				return errors.New("SABR stream stalled awaiting protection status")
			}
			if sErr := r.sleepBackoff(250 * time.Millisecond); sErr != nil {
				return sErr
			}
			continue
		}
		if !outcome.gotMedia {
			if r.hasBufRange && r.approxDurationMs > 0 && r.bufEndMs >= r.approxDurationMs-1000 {
				r.eof = true
				break
			}
			emptyCount++
			if emptyCount >= maxSABREmptyResponses {
				if r.hasBufRange {
					r.eof = true
					break
				}
				return errors.New("SABR server returned no audio segments")
			}
		} else {
			emptyCount = 0
		}
	}

	return nil
}

type sabrResponseOutcome struct {
	gotMedia        bool
	redirected      bool
	reloadRequested bool
	spsRejected     bool
	spsPending      bool
	spsMaxRetries   int
}

func (r *sabrAudioReader) consumeUMPResponse(body io.Reader, reqStart time.Time) (sabrResponseOutcome, error) {
	var outcome sabrResponseOutcome
	var mediaBytes int64
	clear(r.pendingSegments)

	err := parseUMPStream(body, func(partType uint32, payload []byte) error {
		switch partType {
		case umpPartSabrError:
			se, err := decodeSabrError(payload)
			if err != nil {
				return err
			}
			return fmt.Errorf("SABR error: %s (code=%d)", se.Type, se.Code)

		case umpPartSabrRedirect:
			newURL, err := decodeSabrRedirect(payload)
			if err != nil {
				return err
			}
			if parsed, pErr := url.Parse(strings.TrimSpace(newURL)); pErr == nil &&
				(parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
				r.curURL = strings.TrimSpace(newURL)
				outcome.redirected = true
			}

		case umpPartReloadPlayerResponse:
			outcome.reloadRequested = true

		case umpPartNextRequestPolicy:
			pol, err := decodeNextRequestPolicy(payload)
			if err != nil {
				return err
			}
			if pol.BackoffTimeMs > 0 {
				r.backoffMs = int(pol.BackoffTimeMs)
			}
			if len(pol.PlaybackCookie) > 0 {
				r.playbackCookie = pol.PlaybackCookie
			}

		case umpPartSabrContextUpdate:
			cu, err := decodeSabrContextUpdate(payload)
			if err != nil || len(cu.Value) == 0 {
				return err
			}
			if cu.WritePolicy == sabrContextWriteKeepExisting {
				if _, exists := r.sabrContexts[cu.Type]; exists {
					return nil
				}
			}
			r.sabrContexts[cu.Type] = cu.Value
			if cu.SendByDefault {
				r.activeContexts[cu.Type] = struct{}{}
			}

		case umpPartSabrContextSendingPolicy:
			pol, err := decodeSabrContextSendingPolicy(payload)
			if err != nil {
				return err
			}
			for _, t := range pol.StartPolicy {
				r.activeContexts[t] = struct{}{}
			}
			for _, t := range pol.StopPolicy {
				delete(r.activeContexts, t)
			}
			for _, t := range pol.DiscardPolicy {
				delete(r.sabrContexts, t)
				delete(r.activeContexts, t)
			}

		case umpPartStreamProtectionStatus:
			sps, err := decodeStreamProtectionStatus(payload)
			if err != nil {
				return err
			}
			switch sps.Status {
			case 2:
				outcome.spsPending = true
			case 3:
				outcome.spsRejected = true
				outcome.spsMaxRetries = int(sps.MaxRetries)
			}

		case umpPartFormatInitMetadata:
			meta, err := decodeFormatInitMetadata(payload)
			if err != nil {
				return err
			}
			if meta.VideoID != "" && r.videoID != "" && meta.VideoID != r.videoID {
				return nil
			}
			if meta.FormatID.Itag != 0 && r.selectedFormat.Itag != 0 && meta.FormatID.Itag != r.selectedFormat.Itag {
				return nil
			}
			r.trackInitialized = true
			if meta.EndSegmentNum > 0 {
				r.endSegmentNum = meta.EndSegmentNum
			}
			if r.approxDurationMs <= 0 {
				if meta.EndTimeMs > 0 {
					r.approxDurationMs = meta.EndTimeMs
				} else if meta.EndTimeTicks > 0 && meta.EndTimeTimescale > 0 {
					r.approxDurationMs = (meta.EndTimeTicks * 1000) / int64(meta.EndTimeTimescale)
				}
			}

		case umpPartMediaHeader:
			mh, err := decodeMediaHeader(payload)
			if err != nil {
				return err
			}
			if mh.VideoID != "" && r.videoID != "" && mh.VideoID != r.videoID {
				return nil
			}
			if effItag := mh.effectiveItag(); effItag != 0 && r.selectedFormat.Itag != 0 && effItag != r.selectedFormat.Itag {
				return nil
			}
			if effXTags := mh.effectiveXTags(); effXTags != "" && r.selectedFormat.XTags != "" && effXTags != r.selectedFormat.XTags {
				return nil
			}
			segNum := mh.SegmentNum
			if mh.IsInitSegment {
				segNum = 0
			}
			if r.completedSegs[segNum] {
				return nil
			}
			r.pendingSegments[mh.HeaderID] = &sabrPendingSegment{header: mh}

		case umpPartMedia:
			headerID, n, ok := readUMPVarIntFromBytes(payload)
			if !ok {
				return nil
			}
			pending := r.pendingSegments[headerID]
			if pending == nil {
				return nil
			}
			chunk := payload[n:]
			if len(chunk) > 0 {
				pending.chunks = append(pending.chunks, chunk)
				pending.loadedBytes += int64(len(chunk))
				mediaBytes += int64(len(chunk))
			}

		case umpPartMediaEnd:
			headerID, _, ok := readUMPVarIntFromBytes(payload)
			if !ok {
				return nil
			}
			pending := r.pendingSegments[headerID]
			if pending == nil {
				return nil
			}
			delete(r.pendingSegments, headerID)
			if pending.header.SegmentLengthBytes > 0 && pending.loadedBytes != pending.header.SegmentLengthBytes {
				log.Printf("SABR: ignoring incomplete segment %d (got=%d want=%d)",
					pending.header.SegmentNum, pending.loadedBytes, pending.header.SegmentLengthBytes)
				return nil
			}
			segData := make([]byte, 0, pending.loadedBytes)
			for _, c := range pending.chunks {
				segData = append(segData, c...)
			}
			if len(segData) == 0 {
				return nil
			}
			segNum := pending.header.SegmentNum
			if pending.header.IsInitSegment {
				segNum = 0
			}
			r.trackInitialized = true
			r.completedSegs[segNum] = true
			r.readySegments[segNum] = segData
			outcome.gotMedia = true
			if !pending.header.IsInitSegment && segNum > 0 {
				startMs := pending.header.effectiveStartMs()
				durMs := pending.header.effectiveDurationMs()
				endMs := startMs + durMs
				if !r.hasBufRange {
					r.hasBufRange = true
					r.bufStartSeg = segNum
					r.bufEndSeg = segNum
					r.bufStartMs = startMs
					r.bufEndMs = endMs
				} else {
					if segNum < r.bufStartSeg {
						r.bufStartSeg = segNum
						r.bufStartMs = startMs
					}
					if segNum > r.bufEndSeg {
						r.bufEndSeg = segNum
					}
					if endMs > r.bufEndMs {
						r.bufEndMs = endMs
					}
				}
				if r.bufEndMs > r.playerTimeMs {
					r.playerTimeMs = r.bufEndMs
				}
			}

		case umpPartEndOfTrack:
			r.endOfTrackSeen = true
		}
		return nil
	})
	if err != nil {
		return outcome, err
	}

	if mediaBytes > 0 {
		elapsed := time.Since(reqStart).Seconds()
		if elapsed > 0.01 {
			r.bandwidthBps = max(int64(float64(mediaBytes)/elapsed), 64_000)
		}
	}
	return outcome, nil
}

func (r *sabrAudioReader) drainReadySegments() {
	if r.nextEmitSeg == 0 {
		if _, hasInit := r.readySegments[0]; !hasInit {
			if seg1, hasSeg1 := r.readySegments[1]; hasSeg1 && audio.IsSupportedContainerHeader(seg1) {
				r.nextEmitSeg = 1
			}
		}
	}
	for {
		seg, ok := r.readySegments[r.nextEmitSeg]
		if !ok {
			break
		}
		delete(r.readySegments, r.nextEmitSeg)
		r.outBuf = append(r.outBuf, seg...)
		r.nextEmitSeg++
	}
}
