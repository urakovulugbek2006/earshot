# Shuffle

**What problem was I solving?** A fair shuffle sounds broken. Fisher-Yates gives
every order the same chance, and most orders have the same artist twice in a
row somewhere.

**What did it do, and what did it measure?** 20,000 shuffles each of two lists:

| | Fair (`rand.Perm`) | `shuffle` |
|---|---|---|
| 12 artists, 12 tracks each: tracks right after one by the same artist | 8.3 % | none |
| — the same artist again within eight tracks | 51 % | 9 % |
| — shuffles with three in a row somewhere | 51 % | none |
| 50 tracks, 15 by one artist, 10 by the next, down to one each: right after one by the same | 20 % | none |
| — shuffles with three in a row somewhere | 75 % | none |

So the complaint is real: a long queue has three in a row every other time. Ours
gives each artist's tracks, in a random order, evenly spaced places with a
random start and some wobble, and sorts by place. A second pass then moves the
neighbours that still met. 500 tracks by 20 artists take 1.2 ms.

**Kept or swapped for a library?** Kept. It is eighty lines with nothing under
them, and it has to run where the queue is.

**What surprised me?** Spacing alone is not enough, and nor is "take the next one
by somebody else": that uses the others up, and ends in a run of whoever has the
most tracks. Whoever has more than half of what is left has to go next. And when
one artist has too many to be kept apart whatever is done, trying anyway pins
the others to the same places each time, so then the plain spacing is left alone.
The tests check both directions: nobody together who need not be, and with one
artist, or all different ones, every track in every place equally often.
