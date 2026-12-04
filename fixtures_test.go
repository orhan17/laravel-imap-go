package imap_test

import (
	"fmt"
	"strings"
)

// The messages below are shaped as mailers send them: Gmail, Outlook,
// Thunderbird, Apple Mail and Russian and Japanese clients.

// plain builds a short UTF-8 message.
func plain(from, subject, body string) string {
	return fmt.Sprintf(`From: %s
To: "Abigail Otwell" <abigail@example.com>
Subject: %s
Date: Fri, 20 Nov 2026 10:00:00 +0000
Message-ID: <%s@example.com>
MIME-Version: 1.0
Content-Type: text/plain; charset=UTF-8
Content-Transfer-Encoding: 8bit

%s
`, from, subject, strings.ReplaceAll(strings.ToLower(subject), " ", "-"), body)
}

// gmailAlternative is multipart/alternative with quoted-printable parts and
// a subject in a UTF-8 encoded word.
const gmailAlternative = `MIME-Version: 1.0
Date: Thu, 19 Nov 2026 18:21:07 +0100
Message-ID: <CAF=xyz123@mail.gmail.com>
Subject: =?UTF-8?B?UmU6IENhZsOpIG1lZXRpbmcg4piV?=
From: =?UTF-8?Q?Jos=C3=A9_Garc=C3=ADa?= <jose@gmail.com>
To: Taylor Otwell <taylor@example.com>, abigail@example.com
Cc: "Dries Vints" <dries@example.com>
In-Reply-To: <original-1@example.com>
References: <thread-0@example.com> <original-1@example.com>
Content-Type: multipart/alternative; boundary="000000000000a1b2c3d4e5f6"

--000000000000a1b2c3d4e5f6
Content-Type: text/plain; charset="UTF-8"
Content-Transfer-Encoding: quoted-printable

See you at the caf=C3=A9 at 10 =E2=98=95

--000000000000a1b2c3d4e5f6
Content-Type: text/html; charset="UTF-8"
Content-Transfer-Encoding: quoted-printable

<div dir=3D"ltr">See you at the <b>caf=C3=A9</b> at 10 =E2=98=95</div>

--000000000000a1b2c3d4e5f6--
`

// thunderbirdMixed is multipart/mixed with an alternative body, an inline
// image referenced by its Content-ID, a PDF with an RFC 2231 Cyrillic file
// name, and a forwarded message.
const thunderbirdMixed = `From: Taylor Otwell <taylor@laravel.com>
To: team@example.com
Subject: Invoice and logo
Date: Wed, 18 Nov 2026 09:15:00 -0500
Message-ID: <4f1c2a@laravel.com>
MIME-Version: 1.0
User-Agent: Mozilla Thunderbird
X-Mailer: Thunderbird 128.0
Content-Type: multipart/mixed; boundary="------------mixed01"

This is a multi-part message in MIME format.
--------------mixed01
Content-Type: multipart/related; boundary="------------related01"

--------------related01
Content-Type: multipart/alternative; boundary="------------alt01"

--------------alt01
Content-Type: text/plain; charset=UTF-8; format=flowed
Content-Transfer-Encoding: 7bit

Invoice attached.

--------------alt01
Content-Type: text/html; charset=UTF-8
Content-Transfer-Encoding: 7bit

<p>Invoice attached.</p><img src="cid:logo@laravel.com">

--------------alt01--

--------------related01
Content-Type: image/png; name="logo.png"
Content-Disposition: inline; filename="logo.png"
Content-Id: <logo@laravel.com>
Content-Transfer-Encoding: base64

iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA
60e6kgAAAABJRU5ErkJggg==
--------------related01--

--------------mixed01
Content-Type: application/pdf
Content-Disposition: attachment;
 filename*=UTF-8''%D0%BE%D1%82%D1%87%D1%91%D1%82.pdf
Content-Transfer-Encoding: base64

JVBERi0xLjQKJcOkw7zDtsOfCjIgMCBvYmoKPDwvTGVuZ3RoIDMgMCBSPj4Kc3RyZWFtCg==

--------------mixed01
Content-Type: message/rfc822
Content-Disposition: attachment

From: billing@example.com
Subject: Original invoice
Date: Tue, 17 Nov 2026 08:00:00 +0000

The original.

--------------mixed01--
`

// outlookCyrillic is a Russian message in windows-1251 with a KOI8-R
// subject, as Outlook and old Russian clients send them.
const outlookCyrillic = "From: =?koi8-r?B?6dfBziDwxdTSz9c=?= <ivan@example.ru>\n" +
	"To: taylor@example.com\n" +
	"Subject: =?koi8-r?B?8NLJ18XULCDNydI=?=\n" +
	"Date: Mon, 16 Nov 2026 12:00:00 +0300\n" +
	"MIME-Version: 1.0\n" +
	"Content-Type: text/plain; charset=\"windows-1251\"\n" +
	"Content-Transfer-Encoding: 8bit\n" +
	"\n" +
	"\xcf\xf0\xe8\xe2\xe5\xf2, \xec\xe8\xf0!\n"

// latin1Raw has a header in 8-bit Latin-1 without encoded words, and a
// quoted-printable ISO-8859-1 body, as some old mailers send.
const latin1Raw = "From: Fran\xe7ois M\xfcller <francois@example.fr>\n" +
	"To: taylor@example.com\n" +
	"Subject: R\xe9union demain\n" +
	"Date: Sun, 15 Nov 2026 08:30:00 +0100 (CET)\n" +
	"MIME-Version: 1.0\n" +
	"Content-Type: text/plain; charset=ISO-8859-1\n" +
	"Content-Transfer-Encoding: quoted-printable\n" +
	"\n" +
	"La r=E9union est =E0 9h. =C0 demain!\n"

// japanese is ISO-2022-JP, as Japanese clients send it.
const japanese = "From: =?ISO-2022-JP?B?GyRCRURDZhsoQg==?= <tanaka@example.jp>\n" +
	"To: taylor@example.com\n" +
	"Subject: =?ISO-2022-JP?B?GyRCJDMkcyRLJEEkTxsoQg==?=\n" +
	"Date: Sat, 14 Nov 2026 09:00:00 +0900\n" +
	"MIME-Version: 1.0\n" +
	"Content-Type: text/plain; charset=ISO-2022-JP\n" +
	"Content-Transfer-Encoding: 7bit\n" +
	"\n" +
	"\x1b$B$3$s$K$A$O\x1b(B\n"

// hostileName has an attachment named to escape the directory it's saved
// in, and one without a name.
const hostileName = `From: mallory@example.com
To: taylor@example.com
Subject: Totally safe
Date: Fri, 13 Nov 2026 10:00:00 +0000
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="b1"

--b1
Content-Type: text/plain

Open me.
--b1
Content-Type: application/octet-stream; name="../../.env"
Content-Disposition: attachment; filename="../../.env"
Content-Transfer-Encoding: base64

QVBQX0tFWT1sZWFrZWQ=
--b1
Content-Type: image/jpeg
Content-Transfer-Encoding: base64

/9j/4AAQSkZJRgABAQ==
--b1
Content-Type: text/plain; charset=utf-8
Content-Disposition: attachment

A text file without a name.
--b1
Content-Type: application/pdf; name="=?UTF-8?B?0YHRh9GR0YIucGRm?="
Content-Transfer-Encoding: base64

JVBERi0x
--b1--
`

// unknownCharset declares a charset nobody knows.
const unknownCharset = `From: robot@example.com
To: taylor@example.com
Subject: Odd charset
Date: Thu, 12 Nov 2026 10:00:00 +0000
MIME-Version: 1.0
Content-Type: text/plain; charset="x-made-up"

Plain ASCII anyway.
`

// truncated is a multipart message cut off before its closing boundary, as
// a mailer that crashed leaves it.
const truncated = `From: crash@example.com
To: taylor@example.com
Subject: Cut off
Date: Wed, 11 Nov 2026 10:00:00 +0000
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="cut"

--cut
Content-Type: text/plain

The first part made it.
--cut
Content-Type: application/pdf
Content-Disposition: attachment; filename="half.pdf"
Content-Transfer-Encoding: base64

JVBERi0x`

// broken has a header line without a colon, which no parser reads.
const broken = "From: broken@example.com\n" +
	"This line is not a header\n" +
	"Subject: Broken\n" +
	"\n" +
	"Body.\n"
