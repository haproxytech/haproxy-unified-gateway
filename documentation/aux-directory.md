# Auxiliary HAProxy configuration directory

HUG starts HAProxy with two configuration sources:

```sh
haproxy -f <cfg-dir>/haproxy.cfg -f <aux-dir>
```

The aux directory is a second source for configuration that HUG does not manage
itself, for example a section client-native does not know or a profile that
managed backends reference:

```haproxy
cloudauth s3-key
    provider s3
    signer sigv4
    region sbg
    token env:S3_ACCESS_KEY env:S3_SECRET_KEY
```

HAProxy loads the main file first and the aux directory after it, so a section
defined in aux can be referenced from the main configuration.

## Location

| Mode | Default | Flag |
|---|---|---|
| In-container (`/usr/local/hug`) | `/usr/local/hug/aux` | `--external-aux-dir` |
| External (`-e`, under `/tmp/hug/etc`) | `/tmp/hug/etc/aux` | `--external-aux-dir` |

HUG creates the directory at startup. HAProxy loads every regular file in it;
subdirectories are not traversed.

## Validation

The directory is passed to `haproxy -c` along with the main configuration, in
the same order HAProxy loads them. A file that HAProxy rejects therefore fails
the commit: the previous configuration keeps running, the listener reports
`Programmed=False` with the parse error, and the applier retries until the file
is fixed.

Do not place HUG-managed frontends, backends or other generated sections in the
aux directory: HUG does not track them and would not reconcile them.
