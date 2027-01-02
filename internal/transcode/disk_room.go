package transcode

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// The look at the disk each conversion takes as it starts.
//
// A request and a batch ask for room before they queue anything
// (DiskHasHeadroom, cmd/bridge's roomForRendition), and nothing holds that
// room for them: jobs queued one by one each find the disk as it was before
// any of them wrote, and together they could fill it. So the worker that
// takes a job asks again, for that job alone and with the same sum
// (RequiredFreeBytes). Several run at once, and the free space alone would
// show each of them the same bytes, so a DiskRoom keeps what the running
// jobs were granted on each volume and counts it in. What they have written
// by then counts twice, as granted and as no longer free, which errs on the
// side of more free space.
//
// One DiskRoom knows the jobs of one pool, or of one run of a command. What
// any other program writes, another bridge among them, it does not know.

// RoomNeed is the most one job holds at once on one volume it writes to.
type RoomNeed struct {
	// Dir lies on that volume, and Role (a ProbeRole*) is what an error
	// names in its place.
	Dir, Role string
	// Bytes is what RequiredFreeBytes is asked of; 0 where the job's facts
	// give no figure, which needs nothing.
	Bytes int64
}

// RoomNeeds is what j holds on each volume it writes to: the projected
// rendition in its variants directory, and its temporary files
// (TempVolumeBytes) in the render scratch. On one volume that is one need,
// the peak of the two together (RenditionHoldOnOneVolume). sameVolume
// answers whether they are on one; nil is SameVolume. The single
// conversion's pre-flight and DiskRoom both ask it, so a job is judged as it
// starts by what it was queued on.
func (j JobSpec) RoomNeeds(sameVolume func(a, b string) (bool, error)) ([]RoomNeed, error) {
	projected := ProjectedSize(j.SourceSize, j.SourceSampleRate, j.SourceBits,
		j.TargetSampleRate, j.TargetBits, DefaultCompressionFactor(j.TargetBits))
	variants := RoomNeed{Dir: j.OutputDir, Role: ProbeRoleVariants, Bytes: projected}
	temp := j.TempVolumeBytes()
	if temp <= 0 {
		return []RoomNeed{variants}, nil
	}
	if sameVolume == nil {
		sameVolume = SameVolume
	}
	scratchDir := RenderScratchDir(j.TempDir)
	shared, err := sameVolume(j.OutputDir, scratchDir)
	if err != nil {
		return nil, fmt.Errorf("check free space for the rendition: compare the %s's volume with the %s's: %w",
			ProbeRoleVariants, ProbeRoleScratch, err)
	}
	if shared {
		variants.Bytes = RenditionHoldOnOneVolume(projected, j.RenderScratchBytes(), temp)
		return []RoomNeed{variants}, nil
	}
	return []RoomNeed{variants, {Dir: scratchDir, Role: ProbeRoleScratch, Bytes: temp}}, nil
}

// RoomProbeError is a job's refusal where role's volume could not be read.
// It names the directory by that role, never by its path.
func RoomProbeError(role string, err error) error {
	return fmt.Errorf("check free space for the rendition: the %s: %w", role, err)
}

// errNoLongerWanted is Take's answer for a job whose batch was cancelled
// while it waited.
var errNoLongerWanted = errors.New("no longer wanted")

// DiskRoomConfig is what a DiskRoom asks. Production sets MinFree alone.
type DiskRoomConfig struct {
	// MinFree is what stays free on each volume (upscale.minFreeBytes),
	// asked anew at every look. Nil is 0.
	MinFree func() int64
	// DiskFree is the free space on a directory's volume, and Volume what
	// tells that volume from another. Nil asks the system, of the nearest
	// directory that exists.
	DiskFree func(dir string) (int64, error)
	Volume   func(dir string) (uint64, error)
	// OnWait, when set, hears of a job right before it waits.
	OnWait func(JobSpec)
}

// DiskRoom grants each conversion its room as it starts. The zero value is
// not ready: NewDiskRoom makes one. A nil one grants everything.
type DiskRoom struct {
	cfg DiskRoomConfig

	mu sync.Mutex
	// granted is what the running jobs were granted on each volume, the
	// margin counted in and what stays free not; running counts those jobs.
	granted map[uint64]int64
	running int
	// changed is closed, and another put in its place, when a job gives its
	// room back and when Recheck is called: whoever waits then asks again.
	changed chan struct{}
}

// NewDiskRoom returns a DiskRoom that has granted nothing yet.
func NewDiskRoom(cfg DiskRoomConfig) *DiskRoom {
	if cfg.MinFree == nil {
		cfg.MinFree = func() int64 { return 0 }
	}
	if cfg.DiskFree == nil {
		cfg.DiskFree = func(dir string) (int64, error) { return AvailableDiskSpace(NearestExistingDir(dir)) }
	}
	if cfg.Volume == nil {
		cfg.Volume = func(dir string) (uint64, error) { return volumeID(NearestExistingDir(dir)) }
	}
	return &DiskRoom{cfg: cfg, granted: make(map[uint64]int64), changed: make(chan struct{})}
}

// Take grants spec its room on each volume it writes to, and release gives
// it back: the caller calls it once the job has ended, however it ended.
//
// A job that does not fit beside the ones running waits until one of them
// gives its room back, and asks again. One that does not fit with nothing
// running is refused (*InsufficientDiskSpaceError), so none waits for ever.
// The wait ends with ctx, and once wanted answers no, which it is asked
// before each wait and after it (nil is always yes): errNoLongerWanted. A
// volume that cannot be read refuses the job (RoomProbeError). A refusal is
// marked as the host's (output_fault.go): it says nothing of the source.
//
// The volumes are read with no lock held, so that one that does not answer
// holds up no job that ends.
func (r *DiskRoom) Take(ctx context.Context, spec JobSpec, wanted func() bool) (release func(), err error) {
	if r == nil {
		return func() {}, nil
	}
	for waited := false; ; waited = true {
		changed := r.changes()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if waited && wanted != nil && !wanted() {
			return nil, errNoLongerWanted
		}
		asks, err := r.look(spec)
		if err != nil {
			return nil, err
		}
		release, granted, err := r.grant(changed, asks)
		if granted || err != nil {
			return release, err
		}
		if wanted != nil && !wanted() {
			return nil, errNoLongerWanted
		}
		r.wait(ctx, spec, changed)
	}
}

// Recheck has every job that waits ask again whether it is wanted, and
// whether it fits: a batch's cancel calls it. Nil-safe.
func (r *DiskRoom) Recheck() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changeLocked()
}

// changes is the channel the next change closes. A caller takes it before it
// looks at anything, so that no change after its look is missed.
func (r *DiskRoom) changes() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changed
}

func (r *DiskRoom) changeLocked() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// roomAsk is one need beside what was read of its volume.
type roomAsk struct {
	RoomNeed
	volume uint64
	free   int64
}

// look reads the volumes spec writes to. Whether two directories are on one
// volume is decided by the same answers the grants are kept under.
func (r *DiskRoom) look(spec JobSpec) ([]roomAsk, error) {
	needs, err := spec.RoomNeeds(func(variants, scratch string) (bool, error) {
		v, err := r.cfg.Volume(variants)
		if err != nil {
			return false, roomFault(RoomNeed{Dir: variants, Role: ProbeRoleVariants}, err)
		}
		s, err := r.cfg.Volume(scratch)
		if err != nil {
			return false, roomFault(RoomNeed{Dir: scratch, Role: ProbeRoleScratch}, err)
		}
		return v == s, nil
	})
	if err != nil {
		return nil, err
	}
	asks := make([]roomAsk, 0, len(needs))
	for _, need := range needs {
		ask := roomAsk{RoomNeed: need}
		if ask.volume, err = r.cfg.Volume(need.Dir); err == nil {
			ask.free, err = r.cfg.DiskFree(need.Dir)
		}
		if err != nil {
			return nil, roomFault(need, RoomProbeError(need.Role, err))
		}
		asks = append(asks, ask)
	}
	return asks, nil
}

// grant decides asks, which were read after changed was taken. Neither
// granted nor an error is a job that has to ask again: another holds room it
// needs, or one gave its room back since the reading, whose file the reading
// may not have seen.
func (r *DiskRoom) grant(changed chan struct{}, asks []roomAsk) (release func(), granted bool, err error) {
	minFree := r.cfg.MinFree()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed != changed {
		return nil, false, nil
	}
	for _, ask := range asks {
		// What the others were granted has to stay free for them, as
		// minFree has to whatever is written.
		keep := SaturatingSum(minFree, r.granted[ask.volume])
		short := CheckRoom(ask.free, ask.Bytes, keep, ask.Dir, ask.Role)
		if short == nil {
			continue
		}
		if r.running > 0 {
			return nil, false, nil
		}
		return nil, false, roomFault(ask.RoomNeed, short)
	}
	for _, ask := range asks {
		r.granted[ask.volume] += RequiredFreeBytes(ask.Bytes, 0)
	}
	r.running++
	return sync.OnceFunc(func() { r.giveBack(asks) }), true, nil
}

func (r *DiskRoom) giveBack(asks []roomAsk) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ask := range asks {
		r.granted[ask.volume] -= RequiredFreeBytes(ask.Bytes, 0)
		if r.granted[ask.volume] <= 0 {
			delete(r.granted, ask.volume)
		}
	}
	r.running--
	r.changeLocked()
}

// wait returns once changed is closed or ctx has ended. One closed already
// is no wait.
func (r *DiskRoom) wait(ctx context.Context, spec JobSpec, changed chan struct{}) {
	select {
	case <-changed:
		return
	default:
	}
	logger.Debug("disk room: a conversion waits for the ones running to give their room back",
		"path", spec.SourceLibraryRel, "variantID", spec.VariantID())
	if r.cfg.OnWait != nil {
		r.cfg.OnWait(spec)
	}
	select {
	case <-changed:
	case <-ctx.Done():
	}
}

// roomFault marks err, a refusal or a volume that could not be read, as a
// fault of the host's output side where need lies. Its text stays err's. A
// volume that could not be read is its volume's fault whatever the cause, a
// permission included: whichever job writes there next shows it is back.
func roomFault(need RoomNeed, err error) error {
	fault := outputFault{where: outputVariants, kind: outputGone, dir: need.Dir, reason: "its free space could not be read"}
	if need.Role == ProbeRoleScratch {
		fault.where = outputScratch
	}
	if errors.Is(err, ErrInsufficientDiskSpace) {
		fault.kind, fault.reason = outputFull, ErrInsufficientDiskSpace.Error()
	} else if _, reason, ok := hostOutputFault(err); ok {
		fault.reason = reason
	}
	return &outputFaultError{fault: fault, err: err}
}
