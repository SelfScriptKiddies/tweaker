package hooks

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bucketLeases = []byte("leases")
	bucketZone   = []byte("zone")
	bucketEvents = []byte("events")
	bucketBodies = []byte("bodies")
	bucketMeta   = []byte("meta")
	zoneKey      = []byte("zone")
	metaNextID   = []byte("next_id")
	metaBytes    = []byte("bytes")
)

const purgeBatch = 500

type Store struct {
	db     *bolt.DB
	mu     sync.Mutex
	closed bool
}

type EventQuery struct {
	Lease  string
	Proto  string
	After  uint64
	Before uint64
	Limit  int
}

func OpenStore(path string) (*Store, error) {
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketLeases, bucketZone, bucketEvents, bucketBodies, bucketMeta} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		meta := tx.Bucket(bucketMeta)
		if meta.Get(metaNextID) == nil {
			b, err := json.Marshal(uint64(1))
			if err != nil {
				return err
			}
			if err := meta.Put(metaNextID, b); err != nil {
				return err
			}
		}
		if meta.Get(metaBytes) == nil {
			b, err := json.Marshal(int64(0))
			if err != nil {
				return err
			}
			if err := meta.Put(metaBytes, b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.db.Close()
}

func (s *Store) ListLeases() ([]Lease, error) {
	leases := make([]Lease, 0)
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketLeases).ForEach(func(k, v []byte) error {
			var l Lease
			if err := json.Unmarshal(v, &l); err != nil {
				return err
			}
			leases = append(leases, l)
			return nil
		})
	})
	return leases, err
}

func (s *Store) GetLease(label string) (Lease, error) {
	var l Lease
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketLeases).Get([]byte(label))
		if raw == nil {
			return ErrNotFound
		}
		return json.Unmarshal(raw, &l)
	})
	return l, err
}

func (s *Store) CreateLease(label string, now time.Time) (Lease, error) {
	l := Lease{Label: label, Created: now, Revision: 1, Default: Response{Status: 200}}
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLeases)
		if b.Get([]byte(label)) != nil {
			return ErrLeaseTaken
		}
		return putJSON(b, []byte(label), l)
	})
	if err != nil {
		return Lease{}, err
	}
	return l, nil
}

func (s *Store) SaveLease(l Lease) (Lease, error) {
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLeases)
		raw := b.Get([]byte(l.Label))
		if raw == nil {
			return ErrNotFound
		}
		var cur Lease
		if err := json.Unmarshal(raw, &cur); err != nil {
			return err
		}
		if cur.Revision != l.Revision {
			return ErrStaleRevision
		}
		l.Revision = cur.Revision + 1
		l.Created = cur.Created
		return putJSON(b, []byte(l.Label), l)
	})
	if err != nil {
		return Lease{}, err
	}
	return l, nil
}

func (s *Store) DeleteLease(label string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		leases := tx.Bucket(bucketLeases)
		key := []byte(label)
		if leases.Get(key) == nil {
			return ErrNotFound
		}
		if err := leases.Delete(key); err != nil {
			return err
		}
		eventIDs, err := leaseEventIDs(tx, label)
		if err != nil {
			return err
		}
		for _, id := range eventIDs {
			if _, _, err := deleteEventInTx(tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) EnsureLeases(now time.Time) (created bool, err error) {
	wrote := false
	err = s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLeases)
		if k, _ := b.Cursor().First(); k != nil {
			return nil
		}
		var label string
		for {
			candidate, err := RandomLabel()
			if err != nil {
				return err
			}
			if b.Get([]byte(candidate)) == nil {
				label = candidate
				break
			}
		}
		l := Lease{Label: label, Created: now, Revision: 1, Default: Response{Status: 200}}
		if err := putJSON(b, []byte(label), l); err != nil {
			return err
		}
		wrote = true
		return nil
	})
	if err != nil {
		return false, err
	}
	created = wrote
	return created, nil
}

func (s *Store) GetZone() (Zone, error) {
	var z Zone
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketZone).Get(zoneKey)
		if raw == nil {
			return nil
		}
		return json.Unmarshal(raw, &z)
	})
	return z, err
}

func (s *Store) SaveZone(z Zone) (Zone, error) {
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketZone)
		var cur Zone
		if raw := b.Get(zoneKey); raw != nil {
			if err := json.Unmarshal(raw, &cur); err != nil {
				return err
			}
		}
		if cur.Revision != z.Revision {
			return ErrStaleRevision
		}
		z.Revision = cur.Revision + 1
		return putJSON(b, zoneKey, z)
	})
	if err != nil {
		return Zone{}, err
	}
	return z, nil
}

func (s *Store) AddEvent(e Event, body []byte) (Event, error) {
	err := s.db.Update(func(tx *bolt.Tx) error {
		id, err := allocateEventID(tx)
		if err != nil {
			return err
		}
		e.ID = id
		if e.Time.IsZero() {
			e.Time = time.Now().UTC()
		}
		record, err := json.Marshal(e)
		if err != nil {
			return err
		}
		key := eventKey(id)
		if err := tx.Bucket(bucketEvents).Put(key, record); err != nil {
			return err
		}
		if err := tx.Bucket(bucketBodies).Put(key, body); err != nil {
			return err
		}
		return adjustBytes(tx, int64(len(record)+len(body)))
	})
	if err != nil {
		return Event{}, err
	}
	return e, nil
}

func (s *Store) ListEvents(q EventQuery) ([]Event, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	events := make([]Event, 0)
	match := func(v []byte) error {
		var e Event
		if err := json.Unmarshal(v, &e); err != nil {
			return err
		}
		if q.Lease != "" && e.Lease != q.Lease {
			return nil
		}
		if q.Proto != "" && e.Proto != q.Proto {
			return nil
		}
		events = append(events, e)
		return nil
	}
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketEvents).Cursor()
		if q.After > 0 {
			var k, v []byte
			if q.After < math.MaxUint64 {
				k, v = c.Seek(eventKey(q.After + 1))
			}
			for k != nil && len(events) < limit {
				if q.Before > 0 && binary.BigEndian.Uint64(k) >= q.Before {
					break
				}
				if err := match(v); err != nil {
					return err
				}
				k, v = c.Next()
			}
			return nil
		}
		var k, v []byte
		if q.Before == 0 {
			k, v = c.Last()
		} else {
			k, v = c.Seek(eventKey(q.Before))
			if k == nil {
				k, v = c.Last()
			} else if binary.BigEndian.Uint64(k) >= q.Before {
				k, v = c.Prev()
			}
		}
		for k != nil && len(events) < limit {
			if err := match(v); err != nil {
				return err
			}
			k, v = c.Prev()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

func (s *Store) GetEvent(id uint64) (Event, []byte, error) {
	var e Event
	var body []byte
	err := s.db.View(func(tx *bolt.Tx) error {
		key := eventKey(id)
		raw := tx.Bucket(bucketEvents).Get(key)
		if raw == nil {
			return ErrNotFound
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		if b := tx.Bucket(bucketBodies).Get(key); b != nil {
			body = append([]byte(nil), b...)
		}
		return nil
	})
	if err != nil {
		return Event{}, nil, err
	}
	return e, body, nil
}

func (s *Store) DeleteEvent(id uint64) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		_, deleted, err := deleteEventInTx(tx, id)
		if err != nil {
			return err
		}
		if !deleted {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) ClearEvents(lease string) (int, error) {
	removed := 0
	err := s.db.Update(func(tx *bolt.Tx) error {
		eventIDs, err := leaseEventIDs(tx, lease)
		if err != nil {
			return err
		}
		for _, id := range eventIDs {
			_, deleted, err := deleteEventInTx(tx, id)
			if err != nil {
				return err
			}
			if deleted {
				removed++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

func (s *Store) Purge(now time.Time, retention time.Duration, maxBytes int64) (int, error) {
	cutoff := now.Add(-retention)
	removed := 0

	for {
		var ids []uint64
		err := s.db.View(func(tx *bolt.Tx) error {
			c := tx.Bucket(bucketEvents).Cursor()
			for k, v := c.First(); k != nil && len(ids) < purgeBatch; k, v = c.Next() {
				var e Event
				if err := json.Unmarshal(v, &e); err != nil {
					return err
				}
				if e.Time.Before(cutoff) {
					ids = append(ids, binary.BigEndian.Uint64(k))
				}
			}
			return nil
		})
		if err != nil {
			return removed, err
		}
		if len(ids) == 0 {
			break
		}
		deleted := 0
		err = s.db.Update(func(tx *bolt.Tx) error {
			for _, id := range ids {
				_, found, err := deleteEventInTx(tx, id)
				if err != nil {
					return err
				}
				if found {
					deleted++
				}
			}
			return nil
		})
		if err != nil {
			return removed, err
		}
		removed += deleted
	}

	for {
		var ids []uint64
		err := s.db.View(func(tx *bolt.Tx) error {
			cur, err := storedBytes(tx)
			if err != nil {
				return err
			}
			if cur <= maxBytes {
				return nil
			}
			c := tx.Bucket(bucketEvents).Cursor()
			for k, _ := c.First(); k != nil && len(ids) < purgeBatch; k, _ = c.Next() {
				ids = append(ids, binary.BigEndian.Uint64(k))
			}
			return nil
		})
		if err != nil {
			return removed, err
		}
		if len(ids) == 0 {
			break
		}
		deleted := 0
		err = s.db.Update(func(tx *bolt.Tx) error {
			cur, err := storedBytes(tx)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if cur <= maxBytes {
					break
				}
				size, found, err := deleteEventInTx(tx, id)
				if err != nil {
					return err
				}
				if found {
					cur -= size
					deleted++
				}
			}
			return nil
		})
		if err != nil {
			return removed, err
		}
		removed += deleted
	}
	return removed, nil
}

func (s *Store) Usage() (events int64, bytes int64, err error) {
	err = s.db.View(func(tx *bolt.Tx) error {
		events = int64(tx.Bucket(bucketEvents).Stats().KeyN)
		var e error
		bytes, e = storedBytes(tx)
		return e
	})
	return events, bytes, err
}

func eventKey(id uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, id)
	return b
}

func putJSON(b *bolt.Bucket, key []byte, v interface{}) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.Put(key, raw)
}

func allocateEventID(tx *bolt.Tx) (uint64, error) {
	meta := tx.Bucket(bucketMeta)
	raw := meta.Get(metaNextID)
	next := uint64(1)
	if raw != nil {
		if err := json.Unmarshal(raw, &next); err != nil {
			return 0, err
		}
	}
	if err := putJSON(meta, metaNextID, next+1); err != nil {
		return 0, err
	}
	return next, nil
}

func storedBytes(tx *bolt.Tx) (int64, error) {
	raw := tx.Bucket(bucketMeta).Get(metaBytes)
	if raw == nil {
		return 0, nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, err
	}
	return n, nil
}

func adjustBytes(tx *bolt.Tx, delta int64) error {
	cur, err := storedBytes(tx)
	if err != nil {
		return err
	}
	return putJSON(tx.Bucket(bucketMeta), metaBytes, cur+delta)
}

func deleteEventInTx(tx *bolt.Tx, id uint64) (int64, bool, error) {
	key := eventKey(id)
	events := tx.Bucket(bucketEvents)
	record := events.Get(key)
	if record == nil {
		return 0, false, nil
	}
	bodies := tx.Bucket(bucketBodies)
	body := bodies.Get(key)
	size := int64(len(record) + len(body))
	if err := events.Delete(key); err != nil {
		return 0, false, err
	}
	if err := bodies.Delete(key); err != nil {
		return 0, false, err
	}
	if err := adjustBytes(tx, -size); err != nil {
		return 0, false, err
	}
	return size, true, nil
}

func leaseEventIDs(tx *bolt.Tx, lease string) ([]uint64, error) {
	var ids []uint64
	err := tx.Bucket(bucketEvents).ForEach(func(k, v []byte) error {
		var e Event
		if err := json.Unmarshal(v, &e); err != nil {
			return err
		}
		if e.Lease == lease {
			ids = append(ids, binary.BigEndian.Uint64(k))
		}
		return nil
	})
	return ids, err
}
