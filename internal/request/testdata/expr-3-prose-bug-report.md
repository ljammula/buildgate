# `expr.Timezone` breaks method calls on `date()` results

With the `expr.Timezone` option set, any expression that calls a method on
(or otherwise uses the result of) `date(...)` as a receiver fails at run time,
while the same expression works without the option:

```go
env := map[string]any{"S": "2024-05-07 23:00:00"}

program, _ := expr.Compile(`date(S).Hour()`, expr.Env(env), expr.Timezone("Europe/Zurich"))
out, err := expr.Run(program, env)
// out == nil
// err: interface conversion: interface {} is time.Location, not string (1:1)
```

Plain `date(S)` works with the option (it returns 23:00 in Europe/Zurich),
and `date(S).Hour()` works without the option (it returns 23). Other shapes
fail the same way, for example `date(S).Format("2006-01-02")`,
`map(Dates, date(#).Hour())`, `all(Dates, date(#).Year() == 2024)`,
`date(S)?.Hour()`, `date(S).Add(duration("2h")).Day()` and
`date(S).Hour() == 23 ? "late" : "early"`.

Expected: with `expr.Timezone(name)` set, every use of a `date(...)` or
`now()` result behaves exactly as without the option, except that the times
are in the configured location. For the example above `date(S).Hour()` must
return 23 and `date(S).Unix()` must return the Unix time of 23:00 in
Europe/Zurich on that day. A `date(str, layout, tz)` call that names its own
time zone keeps using that time zone, also when it is a method receiver or a
method argument.
