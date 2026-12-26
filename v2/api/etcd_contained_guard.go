package main

import (
	"context"
	"errors"
	clientv3 "go.etcd.io/etcd/client/v3"
)

var errRegistryUnconfirmed = errors.New("contained installation changed or unconfirmed")

// Only the isolated operation store uses this facade. Keep the authorization
// check outside the business transaction so a failed check cannot execute
// even its Else branch. Direct writes have no authorization boundary.
type containedKV struct {
	clientv3.KV
	clientv3.Lease
	installed []clientv3.Cmp
}

func (c containedKV) Put(context.Context, string, string, ...clientv3.OpOption) (*clientv3.PutResponse, error) {
	return nil, errRegistryUnconfirmed
}
func (c containedKV) Delete(context.Context, string, ...clientv3.OpOption) (*clientv3.DeleteResponse, error) {
	return nil, errRegistryUnconfirmed
}
func (c containedKV) Do(context.Context, clientv3.Op) (clientv3.OpResponse, error) {
	return clientv3.OpResponse{}, errRegistryUnconfirmed
}
func (c containedKV) Compact(context.Context, int64, ...clientv3.CompactOption) (*clientv3.CompactResponse, error) {
	return nil, errRegistryUnconfirmed
}
func (c containedKV) Txn(ctx context.Context) clientv3.Txn {
	return &containedTxn{outer: c.KV.Txn(ctx), installed: c.installed}
}

type containedTxn struct {
	outer                 clientv3.Txn
	installed, conditions []clientv3.Cmp
	success, failure      []clientv3.Op
}

func (t *containedTxn) If(v ...clientv3.Cmp) clientv3.Txn {
	t.conditions = append(t.conditions, v...)
	return t
}
func (t *containedTxn) Then(v ...clientv3.Op) clientv3.Txn {
	t.success = append(t.success, v...)
	return t
}
func (t *containedTxn) Else(v ...clientv3.Op) clientv3.Txn {
	t.failure = append(t.failure, v...)
	return t
}
func (t *containedTxn) Commit() (*clientv3.TxnResponse, error) {
	if len(t.installed) == 0 {
		return nil, errRegistryUnconfirmed
	}
	r, err := t.outer.If(t.installed...).Then(clientv3.OpTxn(t.conditions, t.success, t.failure)).Commit()
	if err != nil {
		return nil, err
	}
	if r == nil || !r.Succeeded || len(r.Responses) != 1 || r.Responses[0].GetResponseTxn() == nil {
		return nil, errRegistryUnconfirmed
	}
	inner := (*clientv3.TxnResponse)(r.Responses[0].GetResponseTxn())
	inner.Header = r.Header
	return inner, nil
}
