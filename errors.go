package session

import "errors"

var (
	// ErrInvalidArgument 表示参数缺失或不合法。
	ErrInvalidArgument = errors.New("invalid argument")
	// ErrSessionNotFound 表示会话不存在。
	ErrSessionNotFound = errors.New("session not found")
	// ErrSessionIDConflict 表示存储中已存在本次签发的 ID 或其索引。
	ErrSessionIDConflict = errors.New("session ID already in use")
	// ErrSessionDeleted 表示会话已到删除时间，无法继续刷新。
	ErrSessionDeleted = errors.New("session deleted")
)
