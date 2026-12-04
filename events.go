package imap

// MessageNew is dispatched for each message that arrives while a folder is
// idling, as with the imap:idle command.
type MessageNew struct {
	Message *Message `json:"message"`
}

// MessageMoved is dispatched after a message moved. Message is where it
// was, and Moved where it is now.
type MessageMoved struct {
	Message *Message `json:"message"`
	Moved   *Message `json:"moved"`
}

// MessageCopied is dispatched after a message was copied.
type MessageCopied struct {
	Message *Message `json:"message"`
	Copy    *Message `json:"copy"`
}

// MessageDeleted is dispatched after a message was flagged as deleted, and
// expunged when Delete was asked to.
type MessageDeleted struct {
	Message *Message `json:"message"`
}

// MessageRestored is dispatched after a deleted message got its \Deleted
// flag removed.
type MessageRestored struct {
	Message *Message `json:"message"`
}

// FlagNew is dispatched after flags were added to a message.
type FlagNew struct {
	Message *Message `json:"message"`
	Flags   []string `json:"flags"`
}

// FlagDeleted is dispatched after flags were removed from a message.
type FlagDeleted struct {
	Message *Message `json:"message"`
	Flags   []string `json:"flags"`
}

// FolderNew is dispatched after a folder was created.
type FolderNew struct {
	Folder *Folder `json:"folder"`
}

// FolderMoved is dispatched after a folder was renamed.
type FolderMoved struct {
	Old *Folder `json:"old"`
	New *Folder `json:"new"`
}

// FolderDeleted is dispatched after a folder was deleted.
type FolderDeleted struct {
	Folder *Folder `json:"folder"`
}
