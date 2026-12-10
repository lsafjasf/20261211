package quota

import "sync"

// ClusterID identifies one of the two quota ledgers active during migration.
type ClusterID string

const (
	SourceCluster ClusterID = "source"
	TargetCluster ClusterID = "target"
)

// Account is the durable part of one quota bucket in a cluster.
type Account struct {
	Limit int64
	Used  int64
}

// Cluster is an in-memory stand-in for one quota-ledger deployment. Its
// methods are safe for concurrent use; the arbiter still serializes decisions
// so that the two clusters cannot diverge.
type Cluster struct {
	mu       sync.RWMutex
	accounts map[string]Account
}

func NewCluster() *Cluster {
	return &Cluster{accounts: make(map[string]Account)}
}

func (c *Cluster) Seed(id string, limit, used int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.accounts[id] = Account{Limit: limit, Used: used}
}

func (c *Cluster) Snapshot(id string) (Account, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	account, ok := c.accounts[id]
	return account, ok
}

func (c *Cluster) Set(id string, limit, used int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.accounts[id] = Account{Limit: limit, Used: used}
}

func (c *Cluster) Used(id string) int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.accounts[id].Used
}

func (c *Cluster) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.accounts)
}

func (c *Cluster) SnapshotAll() map[string]Account {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]Account, len(c.accounts))
	for id, account := range c.accounts {
		out[id] = account
	}
	return out
}
