package store

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"skycrypt/src/db"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// Every stat key is a leaderboard. Postgres keeps every value (member_values, profile_values); Redis keeps the top
// LEADERBOARD_SIZE entries of each board as a sorted set lb:<key>:<mode>, scored so that higher is better (run
// times are negated). Entries are "m<profile_members.id>" for a player on a profile and "p<profiles.id>" for a
// profile (coop collections, garden). Each entry is on its game mode's board and on "all".
//
// Boards have no TTL, so Redis must evict with volatile-* (every cache key has a TTL). The parent rebuilds every
// board from Postgres when Redis lost some or all of them, when the size or the stats change, and once a day, which also
// refills boards that lost an entry to a player who dropped out of the top.

// Modes are the boards every stat has. "all" mixes every game mode.
var Modes = []string{"all", "normal", "ironman", "stranded", "bingo"}

// modeNames maps profiles.game_mode to its board.
var modeNames = map[int16]string{0: "normal", 1: "ironman", 2: "stranded", 3: "bingo"}

const (
	defaultBoardSize = 1000
	readyKey         = "lb:ready"
	// rebuiltKey is set for rebuildEvery after a full rebuild. It lives in Redis so that a restart, which every
	// deploy is, doesn't rebuild the boards again: a rebuild scans every stored member and took most of the CPU and
	// a few hundred MB for the first minutes after each start.
	rebuiltKey = "lb:rebuilt"
	boardsKey  = "lb:boards"
	// lostKey is the set of boards Redis dropped since the last rebuild. Such a board starts again with only the
	// players whose value changes, so it looks complete while the best ones are missing.
	lostKey      = "lb:lost"
	rebuildEvery = 24 * time.Hour
	checkEvery   = 10 * time.Minute
	// repairEvery is how often lost boards may cause a rebuild, which is too heavy to run each time Redis evicts one.
	repairEvery = 6 * time.Hour
)

var (
	ErrUnknownMode   = errors.New("unknown leaderboard mode")
	ErrUnavailable   = errors.New("leaderboards are unavailable")
	errNoRebuildLock = errors.New("another process is rebuilding the leaderboards")
)

// BoardSize is LEADERBOARD_SIZE (default 1000): how many entries each board keeps. Parsed as 32 bits, so it fits an int everywhere.
func BoardSize() int64 {
	if size, err := strconv.ParseInt(os.Getenv("LEADERBOARD_SIZE"), 10, 32); err == nil && size > 0 {
		return size
	}
	return defaultBoardSize
}

func boardKey(stat, mode string) string { return "lb:" + stat + ":" + mode }

// readyValue changes when the boards must be rebuilt: another size or another set of stats.
func readyValue() string { return fmt.Sprintf("%d:%d", BoardSize(), statsVersion) }

func boardScore(key string, value int64) float64 {
	if Ascending(key) {
		return -float64(value)
	}
	return float64(value)
}

func memberEntity(id int64) string  { return "m" + strconv.FormatInt(id, 10) }
func profileEntity(id int64) string { return "p" + strconv.FormatInt(id, 10) }

func isMode(mode string) bool {
	for _, m := range Modes {
		if m == mode {
			return true
		}
	}
	return false
}

// putScript adds an entry and trims the board to its size. It returns the lowest score left once the board is full,
// which the caller remembers to skip values that can't get on. A known board that isn't there was lost.
var putScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 and redis.call('SISMEMBER', KEYS[2], KEYS[1]) == 1 then
	redis.call('SADD', KEYS[3], KEYS[1])
end
redis.call('ZADD', KEYS[1], ARGV[1], ARGV[2])
redis.call('SADD', KEYS[2], KEYS[1])
local n = redis.call('ZCARD', KEYS[1])
local size = tonumber(ARGV[3])
if n > size then
	redis.call('ZREMRANGEBYRANK', KEYS[1], 0, n - size - 1)
	n = size
end
if n >= size then
	return redis.call('ZRANGE', KEYS[1], 0, 0, 'WITHSCORES')[2]
end
return false`)

// removeScript takes an entry off a board and forgets the board when that was its last one, so that it doesn't count
// as lost.
var removeScript = redis.NewScript(`
if redis.call('ZREM', KEYS[1], ARGV[1]) == 1 and redis.call('EXISTS', KEYS[1]) == 0 then
	redis.call('SREM', KEYS[2], KEYS[1])
end
return 0`)

func loadScripts(ctx context.Context, client redis.Scripter) error {
	if err := putScript.Load(ctx, client).Err(); err != nil {
		return err
	}
	return removeScript.Load(ctx, client).Err()
}

func putEntry(ctx context.Context, pipe redis.Pipeliner, board string, score float64, entity string, size int64) *redis.Cmd {
	return putScript.EvalSha(ctx, pipe, []string{board, boardsKey, lostKey}, score, entity, size)
}

func removeEntry(ctx context.Context, pipe redis.Pipeliner, board, entity string) {
	removeScript.EvalSha(ctx, pipe, []string{board, boardsKey}, entity)
}

// thresholds holds the lowest score of each full board (parent only). A stale threshold only means a value is
// written that the script trims again, or skipped until the next daily rebuild.
var thresholds sync.Map // board -> float64

// boardState is where a record sits: its values, its mode, and whether it belongs on the boards at all (not left,
// deleted or hidden).
type boardState struct {
	values valueSet
	mode   int16
	ranked bool
}

// syncBoards moves an entity from the boards it was on (old, nil when it was on none) to the ones it belongs on
// now. Unchanged values aren't touched, and values below a full board's lowest entry are skipped.
func syncBoards(ctx context.Context, entity string, old *boardState, now boardState) error {
	client, err := db.Redis()
	if err != nil {
		return nil
	}
	defer markRebuildDirty(entity)

	size := BoardSize()
	run := func() error {
		pipe := client.Pipeline()
		type put struct {
			board string
			cmd   *redis.Cmd
		}
		var puts []put

		if old != nil && old.ranked {
			oldMode := modeNames[old.mode]
			for key := range old.values {
				if _, still := now.values[key]; still && now.ranked && old.mode == now.mode {
					continue
				}
				for _, board := range []string{boardKey(key, "all"), boardKey(key, oldMode)} {
					removeEntry(ctx, pipe, board, entity)
					// The board may no longer be full; its old lowest score would keep values off it.
					thresholds.Delete(board)
				}
			}
		}

		if now.ranked {
			mode := modeNames[now.mode]
			sameBoards := old != nil && old.ranked && old.mode == now.mode
			for key, value := range now.values {
				var prev *statValue
				if sameBoards {
					if p, ok := old.values[key]; ok {
						if p.value == value.value {
							continue
						}
						prev = &p
					}
				}
				score := boardScore(key, value.value)
				for _, board := range []string{boardKey(key, "all"), boardKey(key, mode)} {
					if t, ok := thresholds.Load(board); ok && score < t.(float64) {
						// It can't get on, and wasn't on unless its old value was above the line.
						if prev == nil || boardScore(key, prev.value) < t.(float64) {
							continue
						}
					}
					puts = append(puts, put{board, putEntry(ctx, pipe, board, score, entity, size)})
				}
			}
		}

		if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		for _, p := range puts {
			result, err := p.cmd.Result()
			switch {
			case errors.Is(err, redis.Nil):
				thresholds.Delete(p.board)
			case err == nil:
				if text, ok := result.(string); ok {
					if lowest, err := strconv.ParseFloat(text, 64); err == nil {
						thresholds.Store(p.board, lowest)
					}
				}
			}
		}
		return nil
	}

	err = run()
	if err != nil && strings.Contains(err.Error(), "NOSCRIPT") {
		if err := loadScripts(ctx, client); err != nil {
			return err
		}
		err = run()
	}
	return err
}

// forceSync puts an entity on exactly the boards its state says, without trusting what Redis holds: on every board
// of its values when ranked, off all of them otherwise. Used after a rebuild, whose snapshot may be older.
func forceSync(ctx context.Context, entity string, state boardState) error {
	client, err := db.Redis()
	if err != nil {
		return nil
	}
	size := BoardSize()
	run := func() error {
		pipe := client.Pipeline()
		own := modeNames[state.mode]
		for key, value := range state.values {
			for _, mode := range Modes {
				board := boardKey(key, mode)
				if state.ranked && (mode == "all" || mode == own) {
					putEntry(ctx, pipe, board, boardScore(key, value.value), entity, size)
				} else {
					removeEntry(ctx, pipe, board, entity)
				}
			}
		}
		_, err := pipe.Exec(ctx)
		if errors.Is(err, redis.Nil) {
			return nil
		}
		return err
	}
	err = run()
	if err != nil && strings.Contains(err.Error(), "NOSCRIPT") {
		if err := loadScripts(ctx, client); err != nil {
			return err
		}
		err = run()
	}
	return err
}

// rebuildDirty collects the entities synced while a rebuild runs (parent only), so they can be put back after the
// rebuild's older snapshot replaced the boards.
var rebuildDirty = struct {
	sync.Mutex
	active   bool
	entities map[string]struct{}
}{}

func markRebuildDirty(entity string) {
	rebuildDirty.Lock()
	if rebuildDirty.active {
		rebuildDirty.entities[entity] = struct{}{}
	}
	rebuildDirty.Unlock()
}

func runLeaderboards() {
	if client, err := db.Redis(); err == nil {
		_ = loadScripts(context.Background(), client)
	}
	var repaired time.Time
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		if client, err := db.Redis(); err == nil {
			ready, _ := client.Get(ctx, readyKey).Result()
			recent, recentErr := client.Exists(ctx, rebuiltKey).Result()
			due := ready != readyValue() || recent == 0
			if recentErr == nil && !due && time.Since(repaired) >= repairEvery {
				if lost, err := lostBoards(ctx, client); err != nil {
					fmt.Printf("[STORE] could not check the leaderboards: %v\n", err)
				} else if len(lost) > 0 {
					fmt.Printf("[STORE] Redis lost %d leaderboards (%s, ...); rebuilding\n", len(lost), lost[0])
					warnAboutEviction(ctx)
					due, repaired = true, time.Now()
				}
			}
			if recentErr == nil && due {
				if err := rebuildBoards(ctx); err != nil && !errors.Is(err, errNoRebuildLock) {
					fmt.Printf("[STORE] could not rebuild the leaderboards: %v\n", err)
				}
			}
		}
		cancel()
		time.Sleep(checkEvery)
	}
}

// lostBoards returns the boards Redis dropped, whether they are still missing or were started again since.
func lostBoards(ctx context.Context, client *redis.Client) ([]string, error) {
	boards, err := client.SMembers(ctx, boardsKey).Result()
	if err != nil {
		return nil, err
	}
	pipe := client.Pipeline()
	exists := make([]*redis.IntCmd, len(boards))
	for i, board := range boards {
		exists[i] = pipe.Exists(ctx, board)
	}
	if len(boards) > 0 {
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, err
		}
	}
	var missing []any
	for i, board := range boards {
		if exists[i].Val() == 0 {
			missing = append(missing, board)
		}
	}
	if len(missing) > 0 {
		if err := client.SAdd(ctx, lostKey, missing...).Err(); err != nil {
			return nil, err
		}
	}
	return client.SMembers(ctx, lostKey).Result()
}

type topEntry struct {
	score   float64
	id      int64
	profile bool
}

func (e topEntry) entity() string {
	if e.profile {
		return profileEntity(e.id)
	}
	return memberEntity(e.id)
}

// topEntries is a min-heap that keeps the best entries of one board while scanning.
type topEntries []topEntry

func (t topEntries) Len() int           { return len(t) }
func (t topEntries) Less(i, j int) bool { return t[i].score < t[j].score }
func (t topEntries) Swap(i, j int)      { t[i], t[j] = t[j], t[i] }

// Push and Pop are only here for heap.Interface: add uses heap.Fix, which doesn't box every entry.
func (t *topEntries) Push(x any) { *t = append(*t, x.(topEntry)) }
func (t *topEntries) Pop() any {
	old := *t
	last := old[len(old)-1]
	*t = old[:len(old)-1]
	return last
}

func (t *topEntries) add(entry topEntry, size int) {
	if len(*t) < size {
		*t = append(*t, entry)
		heap.Fix(t, len(*t)-1)
		return
	}
	if entry.score > (*t)[0].score {
		(*t)[0] = entry
		heap.Fix(t, 0)
	}
}

// statTops is the top of one stat's boards, in the order of Modes.
type statTops struct {
	key       string
	ascending bool
	modes     []topEntries
}

// boardSet collects the top of every board. Stats are looked up by their number, not their name: a rebuild adds every
// value of every record, and building board names and maps for them was most of its time.
type boardSet struct {
	size  int
	stats []*statTops
}

func (b *boardSet) stat(ctx context.Context, id int32) (*statTops, error) {
	if id >= 0 && int(id) < len(b.stats) && b.stats[id] != nil {
		return b.stats[id], nil
	}
	key, err := statKeyName(ctx, id)
	if err != nil {
		return nil, err
	}
	if missing := int(id) + 1 - len(b.stats); missing > 0 {
		b.stats = append(b.stats, make([]*statTops, missing)...)
	}
	b.stats[id] = &statTops{key: key, ascending: Ascending(key), modes: make([]topEntries, len(Modes))}
	return b.stats[id], nil
}

func (b *boardSet) addRecord(ctx context.Context, id int64, profile bool, mode int16, values []storedValue) {
	own := slices.Index(Modes, modeNames[mode])
	for _, v := range values {
		stat, err := b.stat(ctx, v.id)
		if err != nil {
			// A damaged record, which must not keep the boards from being rebuilt.
			continue
		}
		entry := topEntry{score: float64(v.value), id: id, profile: profile}
		if stat.ascending {
			entry.score = -entry.score
		}
		stat.modes[0].add(entry, b.size)
		if own > 0 {
			stat.modes[own].add(entry, b.size)
		}
	}
}

// rebuildBoards recomputes every board from Postgres in one pass, writes each to a temporary key and renames it into
// place, so readers never see a half-built board. Changes made while it scans are applied again afterwards.
func rebuildBoards(ctx context.Context) error {
	pool := postgres()
	client, err := db.Redis()
	if pool == nil || err != nil {
		return nil
	}
	if ok, err := client.SetNX(ctx, "lb:rebuilding", 1, time.Hour).Result(); err != nil || !ok {
		return errNoRebuildLock
	}
	defer client.Del(context.Background(), "lb:rebuilding")

	// Only boards that existed before the scan can be stale; boards created during it are new and stay.
	before, err := client.SMembers(ctx, boardsKey).Result()
	if err != nil {
		return err
	}
	rebuildDirty.Lock()
	rebuildDirty.active, rebuildDirty.entities = true, map[string]struct{}{}
	rebuildDirty.Unlock()
	defer func() {
		rebuildDirty.Lock()
		rebuildDirty.active, rebuildDirty.entities = false, nil
		rebuildDirty.Unlock()
	}()

	start := time.Now()
	// Up front, so that a stat isn't left out, and its boards deleted, because its name couldn't be read midway.
	if err := loadStatKeys(ctx); err != nil {
		return err
	}
	set := &boardSet{size: int(BoardSize())}
	records := 0
	if err := scanRecords(ctx, pool, `SELECT m.id, p.game_mode, v.data FROM member_values v
			JOIN profile_members m ON m.id = v.member_id
			JOIN profiles p USING (profile_id)
			LEFT JOIN lb_hidden h ON h.uuid = m.player_uuid
			WHERE m.removed_at IS NULL AND p.deleted_at IS NULL AND h.uuid IS NULL`,
		func(id int64, mode int16, values []storedValue) {
			records++
			set.addRecord(ctx, id, false, mode, values)
		}); err != nil {
		return err
	}
	if err := scanRecords(ctx, pool, `SELECT p.id, p.game_mode, v.data FROM profile_values v
			JOIN profiles p USING (profile_id) WHERE p.deleted_at IS NULL AND v.ranked`,
		func(id int64, mode int16, values []storedValue) {
			records++
			set.addRecord(ctx, id, true, mode, values)
		}); err != nil {
		return err
	}

	lost, err := client.SMembers(ctx, lostKey).Result()
	if err != nil {
		return err
	}
	written := map[string]bool{}
	pipe := client.Pipeline()
	for _, stat := range set.stats {
		if stat == nil {
			continue
		}
		for i, top := range stat.modes {
			if len(top) == 0 {
				continue
			}
			board := boardKey(stat.key, Modes[i])
			entries := make([]redis.Z, len(top))
			for j, entry := range top {
				entries[j] = redis.Z{Score: entry.score, Member: entry.entity()}
			}
			temp := board + ":rebuild"
			pipe.Del(ctx, temp)
			pipe.ZAdd(ctx, temp, entries...)
			pipe.Rename(ctx, temp, board)
			pipe.SAdd(ctx, boardsKey, board)
			written[board] = true
			if pipe.Len() >= 400 {
				if _, err := pipe.Exec(ctx); err != nil {
					return err
				}
			}
		}
	}
	for _, board := range before {
		if !written[board] {
			pipe.Del(ctx, board)
			pipe.SRem(ctx, boardsKey, board)
		}
	}
	for _, board := range lost {
		pipe.SRem(ctx, lostKey, board)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	thresholds.Clear()

	// The snapshot is older than whatever was synced while it was taken; put those entities back as they are now.
	rebuildDirty.Lock()
	dirty := rebuildDirty.entities
	rebuildDirty.active, rebuildDirty.entities = false, nil
	rebuildDirty.Unlock()
	for entity := range dirty {
		if err := resyncEntity(ctx, entity); err != nil {
			fmt.Printf("[STORE] could not resync %s after the rebuild: %v\n", entity, err)
		}
	}
	// A player hidden from a child during the scan may be back on the boards from the snapshot.
	if err := sweepHidden(ctx); err != nil {
		fmt.Printf("[STORE] could not take hidden players off the rebuilt boards: %v\n", err)
	}

	if err := client.Set(ctx, readyKey, readyValue(), 0).Err(); err != nil {
		return err
	}
	if err := client.Set(ctx, rebuiltKey, 1, rebuildEvery).Err(); err != nil {
		return err
	}
	fmt.Printf("[STORE] rebuilt %d leaderboards from %d records in %v (%d changed during it)\n",
		len(written), records, time.Since(start).Round(time.Millisecond), len(dirty))
	return nil
}

// resyncEntity puts one member or profile on the boards as Postgres has it now.
func resyncEntity(ctx context.Context, entity string) error {
	members, profiles := splitEntities([]string{entity})
	var row pgx.Row
	switch {
	case len(members) == 1:
		row = postgres().QueryRow(ctx, `SELECT v.seen_at, v.data, p.game_mode,
				m.removed_at IS NULL AND p.deleted_at IS NULL AND h.uuid IS NULL
			FROM member_values v
			JOIN profile_members m ON m.id = v.member_id
			JOIN profiles p USING (profile_id)
			LEFT JOIN lb_hidden h ON h.uuid = m.player_uuid
			WHERE v.member_id = $1`, members[0])
	case len(profiles) == 1:
		row = postgres().QueryRow(ctx, `SELECT v.seen_at, v.data, p.game_mode, v.ranked
			FROM profile_values v JOIN profiles p USING (profile_id) WHERE p.id = $1`, profiles[0])
	default:
		return nil
	}

	var seenAt time.Time
	var data []byte
	var state boardState
	if err := row.Scan(&seenAt, &data, &state.mode, &state.ranked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	values, err := decodeValues(ctx, data, seenAt)
	if err != nil {
		return err
	}
	state.values = values
	return forceSync(ctx, entity, state)
}

// sweepHidden takes every hidden player's entries off the boards.
func sweepHidden(ctx context.Context) error {
	rows, err := postgres().Query(ctx, `SELECT v.member_id FROM member_values v
		JOIN profile_members m ON m.id = v.member_id JOIN lb_hidden h ON h.uuid = m.player_uuid`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := resyncEntity(ctx, memberEntity(id)); err != nil {
			return err
		}
	}
	return nil
}

// scanRecords calls each with every record of a query. values is reused for the next record.
func scanRecords(ctx context.Context, pool *pgxpool.Pool, sql string, each func(id int64, mode int16, values []storedValue)) error {
	rows, err := pool.Query(ctx, sql)
	if err != nil {
		return err
	}
	defer rows.Close()
	var buffer []storedValue
	for rows.Next() {
		var id int64
		var mode int16
		var data []byte
		if err := rows.Scan(&id, &mode, &data); err != nil {
			return err
		}
		values, err := readValues(ctx, data, buffer[:0])
		if err != nil {
			continue
		}
		buffer = values
		each(id, mode, values)
	}
	return rows.Err()
}

// warnAboutEviction says so at startup when Redis may evict leaderboards.
func warnAboutEviction(ctx context.Context) {
	client, err := db.Redis()
	if err != nil {
		return
	}
	config, err := client.ConfigGet(ctx, "maxmemory-policy").Result()
	if err != nil {
		return
	}
	if policy := config["maxmemory-policy"]; strings.HasPrefix(policy, "allkeys") {
		fmt.Printf("[STORE] Redis evicts with %s, which can drop leaderboards; use volatile-lfu (they get rebuilt, but go missing until then)\n", policy)
	}
}

// Player is a member of a profile entry.
type Player struct {
	UUID     string
	Username string
}

// Entry is one ranked player on a profile, or one profile.
type Entry struct {
	Rank      int64
	Profile   bool // a profile entry (coop collections, garden); Members lists who is on it
	UUID      string
	Username  string
	Members   []Player
	ProfileID string
	CuteName  string
	GameMode  string
	Raw       int64
	// UpdatedAt is when the value was last visible; SeenAt is when the profile was last fetched. UpdatedAt before
	// SeenAt means the player hid it from the API since, and the value is the last one known.
	UpdatedAt time.Time
	SeenAt    time.Time
}

type Page struct {
	Total   int64
	Ready   bool
	Entries []Entry
}

// scoreAbove is the ZCOUNT bound for scores strictly above score. One more than their count is an entry's rank, which
// entries with the same score share.
func scoreAbove(score float64) string {
	return "(" + strconv.FormatFloat(score, 'f', -1, 64)
}

// LeaderboardPage returns entries offset to offset+limit-1 of a board, best first.
func LeaderboardPage(ctx context.Context, key, mode string, offset, limit int64) (Page, error) {
	if !isMode(mode) {
		return Page{}, ErrUnknownMode
	}
	client, err := db.Redis()
	if err != nil || postgres() == nil {
		return Page{}, ErrUnavailable
	}

	board := boardKey(key, mode)
	pipe := client.Pipeline()
	total := pipe.ZCard(ctx, board)
	ready := pipe.Get(ctx, readyKey)
	lost := pipe.SIsMember(ctx, lostKey, board)
	ranked := pipe.ZRevRangeWithScores(ctx, board, offset, offset+limit-1)
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return Page{}, err
	}

	page := Page{Total: total.Val(), Ready: ready.Val() == readyValue() && !lost.Val()}
	entities := make([]string, 0, len(ranked.Val()))
	scores := map[string]float64{}
	ranks := make([]int64, len(ranked.Val()))
	for i, z := range ranked.Val() {
		entity := fmt.Sprint(z.Member)
		entities = append(entities, entity)
		scores[entity] = z.Score
		switch {
		case i > 0 && z.Score == ranked.Val()[i-1].Score:
			ranks[i] = ranks[i-1]
		case i > 0 || offset == 0:
			ranks[i] = offset + int64(i) + 1
		default:
			// The first entry of a page may be tied with entries on the page before it.
			above, err := client.ZCount(ctx, board, scoreAbove(z.Score), "+inf").Result()
			if err != nil {
				return Page{}, err
			}
			ranks[i] = above + 1
		}
	}

	details, err := entryDetails(ctx, key, entities)
	if err != nil {
		return Page{}, err
	}
	for i, entity := range entities {
		entry, ok := details[entity]
		if !ok {
			// Purged since it was ranked; the next rebuild drops it.
			continue
		}
		entry.Rank = ranks[i]
		entry.Raw = int64(math.Abs(scores[entity]))
		page.Entries = append(page.Entries, entry)
	}
	return page, nil
}

func splitEntities(entities []string) (members, profiles []int64) {
	for _, entity := range entities {
		if len(entity) < 2 {
			continue
		}
		id, err := strconv.ParseInt(entity[1:], 10, 64)
		if err != nil {
			continue
		}
		switch entity[0] {
		case 'm':
			members = append(members, id)
		case 'p':
			profiles = append(profiles, id)
		}
	}
	return members, profiles
}

// A coop member who was never looked up has no fruit name of their own; a partner's is close enough.
const cuteNameSQL = `coalesce(m.cute_name, (SELECT o.cute_name FROM profile_members o
	WHERE o.profile_id = m.profile_id AND o.cute_name IS NOT NULL LIMIT 1), '')`

// entryDetails loads who each entity is and when its value of key was last visible.
//
// Records are read after their query's rows are closed: reading one can query stat_keys, and doing that while the
// rows still held a connection let 8 pages at once wait forever for a second one, with every connection taken.
func entryDetails(ctx context.Context, key string, entities []string) (map[string]Entry, error) {
	out := make(map[string]Entry, len(entities))
	records := make(map[string][]byte, len(entities))
	members, profiles := splitEntities(entities)
	pool := postgres()

	if len(members) > 0 {
		rows, err := pool.Query(ctx, `SELECT m.id, m.player_uuid, m.profile_id, `+cuteNameSQL+`, p.game_mode,
				coalesce(pl.username, ''), v.seen_at, v.data
			FROM profile_members m
			JOIN profiles p USING (profile_id)
			JOIN member_values v ON v.member_id = m.id
			LEFT JOIN players pl ON pl.uuid = m.player_uuid
			WHERE m.id = ANY($1)`, members)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var player, profile [16]byte
			var mode int16
			var data []byte
			var entry Entry
			if err := rows.Scan(&id, &player, &profile, &entry.CuteName, &mode, &entry.Username, &entry.SeenAt, &data); err != nil {
				rows.Close()
				return nil, err
			}
			entry.UUID = formatUUID(player)
			entry.ProfileID = dashedUUID(profile)
			entry.GameMode = modeNames[mode]
			out[memberEntity(id)], records[memberEntity(id)] = entry, data
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	if len(profiles) > 0 {
		rows, err := pool.Query(ctx, `SELECT p.id, p.profile_id, p.game_mode, v.seen_at, v.data,
				coalesce((SELECT o.cute_name FROM profile_members o WHERE o.profile_id = p.profile_id AND o.cute_name IS NOT NULL LIMIT 1), '')
			FROM profiles p JOIN profile_values v USING (profile_id) WHERE p.id = ANY($1)`, profiles)
		if err != nil {
			return nil, err
		}
		byProfile := map[[16]byte]string{}
		for rows.Next() {
			var id int64
			var profile [16]byte
			var mode int16
			var data []byte
			entry := Entry{Profile: true}
			if err := rows.Scan(&id, &profile, &mode, &entry.SeenAt, &data, &entry.CuteName); err != nil {
				rows.Close()
				return nil, err
			}
			entry.ProfileID = dashedUUID(profile)
			entry.GameMode = modeNames[mode]
			out[profileEntity(id)], records[profileEntity(id)] = entry, data
			byProfile[profile] = profileEntity(id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}

		ids := make([][16]byte, 0, len(byProfile))
		for id := range byProfile {
			ids = append(ids, id)
		}
		rows, err = pool.Query(ctx, `SELECT m.profile_id, m.player_uuid, coalesce(pl.username, '')
			FROM profile_members m LEFT JOIN players pl ON pl.uuid = m.player_uuid
			WHERE m.profile_id = ANY($1) AND m.removed_at IS NULL ORDER BY m.id`, ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var profile, player [16]byte
			var username string
			if err := rows.Scan(&profile, &player, &username); err != nil {
				rows.Close()
				return nil, err
			}
			entity := byProfile[profile]
			entry := out[entity]
			entry.Members = append(entry.Members, Player{UUID: formatUUID(player), Username: username})
			out[entity] = entry
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	for entity, entry := range out {
		entry.UpdatedAt = valueUpdatedAt(ctx, records[entity], entry.SeenAt, key)
		out[entity] = entry
	}
	return out, nil
}

// valueUpdatedAt returns when a record's value of a stat was last visible.
func valueUpdatedAt(ctx context.Context, data []byte, seenAt time.Time, key string) time.Time {
	id, ok, err := statKeyID(ctx, key)
	if err != nil || !ok {
		return seenAt
	}
	values, err := readValues(ctx, data, nil)
	if err != nil {
		return seenAt
	}
	for _, v := range values {
		if v.id == id {
			return seenAt.Add(-v.age)
		}
	}
	return seenAt
}

// dashedUUID formats a profile id the way Hypixel sends it.
func dashedUUID(id [16]byte) string {
	s := formatUUID(id)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

// ProfileRanks is one profile of a player with every board it is on.
type ProfileRanks struct {
	ProfileID string
	CuteName  string
	GameMode  string
	SeenAt    time.Time
	Ranks     []StatRank
}

type StatRank struct {
	Key       string
	Profile   bool  // ranked as the whole profile (coop collections, garden)
	Rank      int64 // among all modes; tied entries share it
	ModeRank  int64 // within the profile's game mode
	Position  int64 // place on the all modes board, unique even among tied entries
	Raw       int64
	UpdatedAt time.Time
	// SeenAt is when the record this value is in was last written; UpdatedAt before it means the value is outdated.
	SeenAt time.Time
}

// PlayerRanks returns every board each active profile of a player is on, as the player and as the profile.
func PlayerRanks(ctx context.Context, uuidText string) ([]ProfileRanks, error) {
	uuid, err := parseUUID(uuidText)
	if err != nil {
		return nil, err
	}
	pool := postgres()
	client, err := db.Redis()
	if pool == nil || err != nil {
		return nil, ErrUnavailable
	}

	rows, err := pool.Query(ctx, `SELECT m.id, p.id, m.profile_id, `+cuteNameSQL+`, p.game_mode, v.seen_at, v.data,
			pv.seen_at, pv.data
		FROM profile_members m
		JOIN profiles p USING (profile_id)
		JOIN member_values v ON v.member_id = m.id
		LEFT JOIN profile_values pv ON pv.profile_id = m.profile_id
		WHERE m.player_uuid = $1 AND m.removed_at IS NULL AND p.deleted_at IS NULL AND v.ranked
		ORDER BY m.id`, uuid)
	if err != nil {
		return nil, err
	}
	type membership struct {
		profile        ProfileRanks
		memberID       int64
		profileID      int64
		mode           string
		member, shared valueSet
		sharedSeen     time.Time

		data, sharedData []byte
	}
	var found []membership
	for rows.Next() {
		var m membership
		var profileUUID [16]byte
		var gameMode int16
		var profileSeen *time.Time
		if err := rows.Scan(&m.memberID, &m.profileID, &profileUUID, &m.profile.CuteName, &gameMode, &m.profile.SeenAt,
			&m.data, &profileSeen, &m.sharedData); err != nil {
			rows.Close()
			return nil, err
		}
		m.profile.ProfileID = dashedUUID(profileUUID)
		m.mode = modeNames[gameMode]
		m.profile.GameMode = m.mode
		if profileSeen != nil {
			m.sharedSeen = *profileSeen
		}
		found = append(found, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// After the rows are closed; see entryDetails.
	memberships := make([]membership, 0, len(found))
	for _, m := range found {
		if m.member, err = decodeValues(ctx, m.data, m.profile.SeenAt); err != nil {
			continue
		}
		if m.sharedData != nil {
			m.shared, _ = decodeValues(ctx, m.sharedData, m.sharedSeen)
		}
		memberships = append(memberships, m)
	}

	type queued struct {
		key                 string
		entity              string
		profile             bool
		all, mode           *redis.IntCmd
		aboveAll, aboveMode *redis.IntCmd
		value               statValue
		seenAt              time.Time
	}
	run := func(pipe redis.Pipeliner) error {
		if pipe.Len() == 0 {
			return nil
		}
		if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		return nil
	}

	// Most players are on few of the boards they have a value for, so find those first and rank only them.
	pipe := client.Pipeline()
	commands := make([][]queued, len(memberships))
	for i, m := range memberships {
		for _, side := range []struct {
			values  valueSet
			entity  string
			profile bool
			seenAt  time.Time
		}{{m.member, memberEntity(m.memberID), false, m.profile.SeenAt}, {m.shared, profileEntity(m.profileID), true, m.sharedSeen}} {
			for key, value := range side.values {
				commands[i] = append(commands[i], queued{
					key: key, entity: side.entity, profile: side.profile, value: value, seenAt: side.seenAt,
					all: pipe.ZRevRank(ctx, boardKey(key, "all"), side.entity),
				})
			}
		}
	}
	if err := run(pipe); err != nil {
		return nil, err
	}

	pipe = client.Pipeline()
	for i, m := range memberships {
		commands[i] = slices.DeleteFunc(commands[i], func(c queued) bool { return c.all.Err() != nil })
		for j := range commands[i] {
			c := &commands[i][j]
			above := scoreAbove(boardScore(c.key, c.value.value))
			c.mode = pipe.ZRevRank(ctx, boardKey(c.key, m.mode), c.entity)
			c.aboveAll = pipe.ZCount(ctx, boardKey(c.key, "all"), above, "+inf")
			c.aboveMode = pipe.ZCount(ctx, boardKey(c.key, m.mode), above, "+inf")
		}
	}
	if err := run(pipe); err != nil {
		return nil, err
	}

	out := make([]ProfileRanks, 0, len(memberships))
	for i, m := range memberships {
		profile := m.profile
		for _, c := range commands[i] {
			if c.mode.Err() != nil {
				continue
			}
			profile.Ranks = append(profile.Ranks, StatRank{
				Key: c.key, Profile: c.profile, Rank: c.aboveAll.Val() + 1, ModeRank: c.aboveMode.Val() + 1,
				Position: c.all.Val() + 1, Raw: c.value.value, UpdatedAt: c.value.updatedAt, SeenAt: c.seenAt,
			})
		}
		out = append(out, profile)
	}
	return out, nil
}

// HiddenPlayer is a player kept off the leaderboards.
type HiddenPlayer struct {
	UUID     string
	Username string
	Reason   string
	HiddenAt time.Time
}

// HidePlayer takes a player off every leaderboard until UnhidePlayer. Their coops' profile entries stay.
func HidePlayer(ctx context.Context, uuidText, reason string) error {
	return setHidden(ctx, uuidText, func(uuid [16]byte) error {
		_, err := postgres().Exec(ctx, `INSERT INTO lb_hidden (uuid, reason) VALUES ($1, $2)
			ON CONFLICT (uuid) DO UPDATE SET reason = excluded.reason`, uuid, reason)
		return err
	})
}

func UnhidePlayer(ctx context.Context, uuidText string) error {
	return setHidden(ctx, uuidText, func(uuid [16]byte) error {
		_, err := postgres().Exec(ctx, `DELETE FROM lb_hidden WHERE uuid = $1`, uuid)
		return err
	})
}

func setHidden(ctx context.Context, uuidText string, change func([16]byte) error) error {
	uuid, err := parseUUID(uuidText)
	if err != nil {
		return err
	}
	if postgres() == nil {
		return ErrUnavailable
	}
	if err := change(uuid); err != nil {
		return err
	}
	return reconcileMembers(ctx, `m.player_uuid = $1`, uuid)
}

// reconcileMembers puts every member record matching where (over profile_members m) on exactly the boards it
// belongs on now: off when the member left, the profile was deleted or the player is hidden, back on otherwise. Only
// records whose state changed are touched, each under its profile's lock.
func reconcileMembers(ctx context.Context, where string, args ...any) error {
	rows, err := postgres().Query(ctx, `SELECT m.profile_id, v.member_id
		FROM member_values v
		JOIN profile_members m ON m.id = v.member_id
		JOIN profiles p USING (profile_id)
		LEFT JOIN lb_hidden h ON h.uuid = m.player_uuid
		WHERE (`+where+`) AND (v.game_mode <> p.game_mode
			OR v.ranked <> (m.removed_at IS NULL AND p.deleted_at IS NULL AND h.uuid IS NULL))`, args...)
	if err != nil {
		return err
	}
	byProfile := map[[16]byte][]int64{}
	for rows.Next() {
		var profile [16]byte
		var id int64
		if err := rows.Scan(&profile, &id); err != nil {
			rows.Close()
			return err
		}
		byProfile[profile] = append(byProfile[profile], id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for profile, ids := range byProfile {
		err := withProfileLock(ctx, profile, func() error {
			for _, id := range ids {
				if err := reconcileMember(ctx, id); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// reconcileMember re-reads one record under its profile's lock and moves it if its state still differs.
func reconcileMember(ctx context.Context, id int64) error {
	var seenAt time.Time
	var data []byte
	var old, now boardState
	err := postgres().QueryRow(ctx, `SELECT v.seen_at, v.game_mode, v.ranked, v.data,
			p.game_mode, m.removed_at IS NULL AND p.deleted_at IS NULL AND h.uuid IS NULL
		FROM member_values v
		JOIN profile_members m ON m.id = v.member_id
		JOIN profiles p USING (profile_id)
		LEFT JOIN lb_hidden h ON h.uuid = m.player_uuid
		WHERE v.member_id = $1`, id).Scan(&seenAt, &old.mode, &old.ranked, &data, &now.mode, &now.ranked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if old.ranked == now.ranked && old.mode == now.mode {
		return nil
	}
	values, err := decodeValues(ctx, data, seenAt)
	if err != nil {
		return err
	}
	old.values, now.values = values, values
	if err := syncBoards(ctx, memberEntity(id), rankedOnly(&old), now); err != nil {
		return err
	}
	_, err = postgres().Exec(ctx, `UPDATE member_values SET ranked = $2, game_mode = $3 WHERE member_id = $1`,
		id, now.ranked, now.mode)
	return err
}

// reconcileProfiles does the same for profile records: off the boards once the profile is deleted or every active
// member is hidden.
func reconcileProfiles(ctx context.Context, profileIDs [][16]byte) error {
	rows, err := postgres().Query(ctx, `SELECT v.profile_id FROM profile_values v JOIN profiles p USING (profile_id)
		WHERE v.profile_id = ANY($1) AND (v.game_mode <> p.game_mode OR v.ranked <> (p.deleted_at IS NULL))`, profileIDs)
	if err != nil {
		return err
	}
	var changed [][16]byte
	for rows.Next() {
		var id [16]byte
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		changed = append(changed, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, profile := range changed {
		err := withProfileLock(ctx, profile, func() error {
			// An empty update re-reads the record and its state and moves it.
			return updateProfileRecordLocked(ctx, profile, time.Time{}, nil, func(string) bool { return false })
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func HiddenPlayers(ctx context.Context) ([]HiddenPlayer, error) {
	pool := postgres()
	if pool == nil {
		return nil, ErrUnavailable
	}
	rows, err := pool.Query(ctx, `SELECT h.uuid, coalesce(p.username, ''), h.reason, h.hidden_at
		FROM lb_hidden h LEFT JOIN players p USING (uuid) ORDER BY h.hidden_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []HiddenPlayer
	for rows.Next() {
		var uuid [16]byte
		var hidden HiddenPlayer
		if err := rows.Scan(&uuid, &hidden.Username, &hidden.Reason, &hidden.HiddenAt); err != nil {
			return nil, err
		}
		hidden.UUID = formatUUID(uuid)
		out = append(out, hidden)
	}
	return out, rows.Err()
}
